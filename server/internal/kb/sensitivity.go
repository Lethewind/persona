package kb

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func normalizeSensitiveCategories(cats []string) []string {
	var out []string
	for _, raw := range cats {
		c := strings.TrimSpace(strings.ToLower(raw))
		if kbwire.IsSensitiveCategory(c) && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return out
}

func mergeSensitiveCategories(existing, added []string) []string {
	if len(existing) == 0 && len(added) == 0 {
		return nil
	}
	combined := make([]string, 0, len(existing)+len(added))
	combined = append(combined, existing...)
	combined = append(combined, added...)
	return normalizeSensitiveCategories(combined)
}

func applySensitiveCategories(cats []string, t *Tagging) {
	norm := normalizeSensitiveCategories(cats)
	if len(norm) == 0 {
		return
	}
	t.SensitiveCategories = mergeSensitiveCategories(t.SensitiveCategories, norm)
}

func applySensitiveItem(cats []string, it *Item) {
	norm := normalizeSensitiveCategories(cats)
	if len(norm) == 0 {
		return
	}
	existingCat := strings.TrimSpace(strings.ToLower(it.Category))
	alreadyUntyped := it.Sensitive && !kbwire.IsSensitiveCategory(existingCat)
	combined := mergeSensitiveCategories(it.SensitiveCategories, norm)
	if kbwire.IsSensitiveCategory(existingCat) {
		combined = mergeSensitiveCategories(combined, []string{existingCat})
	}
	it.SensitiveCategories = combined
	it.Sensitive = true
	if alreadyUntyped || len(combined) != 1 {
		// Monotonic fail-closed: once an item is sensitive without a single category (explicitly
		// untyped sensitive or carrying multiple distinct sensitive categories), never narrow Category
		// back to a single category on subsequent updates.
		it.Category = ""
		return
	}
	it.Category = combined[0]
}

// mergeItemSensitivity monotonically merges src's sensitivity metadata into dst without downgrading untyped or
// multi-category sensitivity. It reports whether dst's sensitivity fields changed.
func mergeItemSensitivity(dst, src *Item) bool {
	if dst == nil || src == nil {
		return false
	}
	srcSens, srcCat := SensitivityOfItem(src)
	if !srcSens {
		return false
	}
	prevSens, prevCat := dst.Sensitive, dst.Category
	prevCats := slices.Clone(dst.SensitiveCategories)
	srcCats := normalizeSensitiveCategories(src.SensitiveCategories)
	if kbwire.IsSensitiveCategory(srcCat) {
		srcCats = mergeSensitiveCategories(srcCats, []string{srcCat})
	}
	if len(srcCats) > 0 {
		applySensitiveItem(srcCats, dst)
	}
	if srcCat == "" {
		// src was explicitly untyped sensitive or multi-category: preserve fail-closed untyped state.
		dst.Sensitive = true
		dst.Category = ""
	}
	return dst.Sensitive != prevSens || dst.Category != prevCat || !slices.Equal(dst.SensitiveCategories, prevCats)
}

// SensitivityOfTagging reports whether an entity's add-only SensitiveCategories make it sensitive, and its single
// category when exactly one distinct sensitive category is present ("" when multiple, so single-category grants fail closed).
func SensitivityOfTagging(t Tagging) (sensitive bool, category string) {
	cats := normalizeSensitiveCategories(t.SensitiveCategories)
	switch len(cats) {
	case 0:
		return false, ""
	case 1:
		return true, cats[0]
	default:
		return true, ""
	}
}

// SensitivityOfItem reports an item's effective sensitivity and single category across Sensitive, Category, and
// add-only SensitiveCategories. Untyped sensitive items or items spanning multiple categories return (true, "").
func SensitivityOfItem(it *Item) (sensitive bool, category string) {
	if it == nil {
		return false, ""
	}
	cat := strings.TrimSpace(strings.ToLower(it.Category))
	catSens := kbwire.IsSensitiveCategory(cat)
	if it.Sensitive && !catSens {
		return true, ""
	}
	cats := normalizeSensitiveCategories(it.SensitiveCategories)
	if catSens {
		cats = mergeSensitiveCategories(cats, []string{cat})
	}
	switch len(cats) {
	case 0:
		return false, ""
	case 1:
		return true, cats[0]
	default:
		return true, ""
	}
}

func applyEntrySensitivity(en *Entry, sens bool, cat string) {
	if sens {
		en.Sensitive = true
		en.Category = cat
	}
}

// EntitySensitivity reports the effective sensitivity and single category (empty when untyped or multi-category) of any
// stored knowledge-base entity kind.
func (e *Engine) EntitySensitivity(kind, id string) (sensitive bool, category string, exists bool) {
	if e == nil || e.Store == nil || id == "" {
		return false, "", false
	}
	switch kind {
	case KindDoc, KindMeeting, KindEvent:
		it, ok := e.Store.Item(kind, id)
		if !ok {
			return false, "", false
		}
		sens, cat := SensitivityOfItem(it)
		return sens, cat, true
	case KindProject:
		p, ok := e.Store.Project(id)
		if !ok {
			return false, "", false
		}
		sens, cat := SensitivityOfTagging(p.Tagging)
		return sens, cat, true
	case KindPerson:
		p, ok := e.Store.Person(id)
		if !ok {
			return false, "", false
		}
		sens, cat := SensitivityOfTagging(p.Tagging)
		return sens, cat, true
	case KindChat:
		c, ok := e.Store.Chat(id)
		if !ok {
			return false, "", false
		}
		sens, cat := SensitivityOfTagging(c.Tagging)
		return sens, cat, true
	case KindTopic:
		t, ok := e.Store.Topic(id)
		if !ok {
			return false, "", false
		}
		sens, cat := SensitivityOfTagging(t.Tagging)
		return sens, cat, true
	case KindRecording:
		r, ok := e.Store.Recording(id)
		if !ok {
			return false, "", false
		}
		sens, cat := SensitivityOfTagging(r.Tagging)
		return sens, cat, true
	default:
		return false, "", false
	}
}

// EntitySensitivityFromRel resolves a store-relative search path (docs/<id>.json, meetings/<id>.json, events/<id>.json,
// projects/<id>/..., people/<id>/..., chats/<id>/..., topics/<id>/..., recordings/<id>/...) to its entity sensitivity.
func (e *Engine) EntitySensitivityFromRel(rel string) (sensitive bool, category string, ok bool) {
	p := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(rel)), "/")
	kind, rest, found := strings.Cut(p, "/")
	if !found || rest == "" {
		return false, "", false
	}
	var id string
	switch kind {
	case KindDoc, KindMeeting, KindEvent:
		if strings.Contains(rest, "/") {
			return false, "", false
		}
		var hasSuffix bool
		id, hasSuffix = strings.CutSuffix(rest, ".json")
		if !hasSuffix || id == "" {
			return false, "", false
		}
	case KindProject, KindPerson, KindChat, KindTopic, KindRecording:
		id, _, _ = strings.Cut(rest, "/")
		if id == "" || strings.HasPrefix(id, ".") {
			return false, "", false
		}
	default:
		return false, "", false
	}
	return e.EntitySensitivity(kind, id)
}

// DocSensitive reports whether an entity carries sensitive information (explicit flag or a sensitive category).
func DocSensitive(sensitive bool, category string) bool {
	return sensitive || kbwire.IsSensitiveCategory(category)
}

func searchDocIDFromRel(rel string) (string, bool) {
	p := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(rel)), "/")
	rest, ok := strings.CutPrefix(p, KindDoc+"/")
	if !ok || strings.Contains(rest, "/") {
		return "", false
	}
	id, ok := strings.CutSuffix(rest, ".json")
	if !ok {
		// Tiered results group document text with its JSON entry.
		id, ok = strings.CutSuffix(rest, ".md")
	}
	return id, ok && id != ""
}

// DocSkipPath maps a store-relative entity path to its sensitivity for search path filtering.
func DocSkipPath(e *Engine, hide func(sensitive bool, category string) bool) func(rel string) bool {
	return func(rel string) bool {
		if id, doc := searchDocIDFromRel(rel); doc {
			// A missing or unreadable document cannot establish a grant.
			if e == nil || e.Store == nil || SafeID(id) != id {
				return true
			}
			it, exists, err := e.Store.ItemStrict(KindDoc, id)
			if err != nil || !exists {
				return true
			}
			sens, cat := SensitivityOfItem(it)
			return hide != nil && hide(sens, cat)
		}
		sens, cat, ok := e.EntitySensitivityFromRel(rel)
		return ok && hide != nil && hide(sens, cat)
	}
}

// FilterProjectTree removes hidden projects from Ancestors, Children, and Parent, then recomputes Parent and Depth
// from the remaining visible ancestors so hidden parent or child projects never leak through tree views.
func FilterProjectTree(t ProjectTree, hidden func(kind, id string) bool) ProjectTree {
	if hidden == nil {
		return t
	}
	hideRef := func(ref ProjectRef) bool { return hidden(KindProject, ref.ID) }
	t.Ancestors = slices.DeleteFunc(slices.Clone(t.Ancestors), hideRef)
	if t.Ancestors == nil {
		t.Ancestors = []ProjectRef{}
	}
	t.Children = slices.DeleteFunc(slices.Clone(t.Children), hideRef)
	if t.Children == nil {
		t.Children = []ProjectRef{}
	}
	if n := len(t.Ancestors); n > 0 {
		parent := t.Ancestors[n-1]
		t.Parent = &parent
	} else if t.Parent == nil || hideRef(*t.Parent) {
		t.Parent = nil
	}
	t.Depth = 1 + len(t.Ancestors)
	return t
}

// FilterTreeUndo clears a hidden parent from a tree-edit undo payload, returning nil when nothing visible remains.
func FilterTreeUndo(undo *UserUpdate, hidden func(kind, id string) bool) *UserUpdate {
	if undo == nil || hidden == nil {
		return undo
	}
	if undo.Parent != nil && *undo.Parent != "" && hidden(KindProject, *undo.Parent) {
		undo.Parent = nil
	}
	if undo.Parent == nil && undo.Milestones == nil {
		return nil
	}
	return undo
}

// FilterEntries returns entries with any entry hidden by hidden removed (or entries unchanged when hidden is nil),
// scrubbing hidden sources and freshness evidence from each remaining entry.
func FilterEntries(entries []Entry, hidden func(kind, id string) bool) []Entry {
	if hidden == nil || len(entries) == 0 {
		return entries
	}
	out := make([]Entry, 0, len(entries))
	for _, en := range entries {
		if hidden(en.Kind, en.ID) {
			continue
		}
		en.Sources = filterDetailSources(en.Sources, hidden)
		en.Freshness = filterFreshness(en.Freshness, hidden)
		out = append(out, en)
	}
	return out
}

// VisibilityMemo caches hidden decisions for kind/id references within one request. Its zero value is ready for use;
// a request must not share it between goroutines.
type VisibilityMemo struct {
	decisions map[string]bool
}

// Hidden returns the cached decision for kind/id, resolving and caching it once on first use.
func (m *VisibilityMemo) Hidden(kind, id string, resolve func() bool) bool {
	key := kind + "\x00" + id
	if hidden, ok := m.decisions[key]; ok {
		return hidden
	}
	hidden := resolve()
	if m.decisions == nil {
		m.decisions = make(map[string]bool)
	}
	m.decisions[key] = hidden
	return hidden
}

// Len returns the number of cached kind/id decisions.
func (m *VisibilityMemo) Len() int { return len(m.decisions) }

// FilterVisibleSensitive removes entries whose own carried sensitivity is hidden by hide. List paths populate
// Sensitive and Category for every entity kind, so this needs no store reads. It deliberately leaves Sources and
// Freshness untouched: list RPCs page first and scrub only the returned page with ScrubEntryEvidence.
func FilterVisibleSensitive(entries []Entry, hide func(sensitive bool, category string) bool) []Entry {
	if hide == nil || len(entries) == 0 {
		return entries
	}
	out := make([]Entry, 0, len(entries))
	for _, en := range entries {
		if hide(en.Sensitive, en.Category) {
			continue
		}
		out = append(out, en)
	}
	return out
}

// ScrubEntryEvidence returns entries with hidden sources and freshness evidence removed. It copies each entry before
// changing its evidence, so the caller's filtered list and tag calculations are not mutated.
func ScrubEntryEvidence(entries []Entry, hidden func(kind, id string) bool) []Entry {
	if hidden == nil || len(entries) == 0 {
		return entries
	}
	out := make([]Entry, len(entries))
	for i, en := range entries {
		en.Sources = filterDetailSources(en.Sources, hidden)
		en.Freshness = filterFreshness(en.Freshness, hidden)
		out[i] = en
	}
	return out
}

// VisibleParent returns parent unchanged unless hidden reports kind/parent is hidden.
func VisibleParent(parent, kind string, hidden func(kind, id string) bool) string {
	if hidden != nil && parent != "" && hidden(kind, parent) {
		return ""
	}
	return parent
}

// FilterDetail strips hidden entities from a Detail's Links, Removed, Sources, Freshness evidence, and raw Meta JSON
// fields so RPC, HTTP, and outward-rendered entity views do not leak hidden linked or excluded entities.
func FilterDetail(d *Detail, hidden func(kind, id string) bool) {
	if d == nil || hidden == nil {
		return
	}
	hideEntry := func(en Entry) bool { return hidden(en.Kind, en.ID) }
	d.Links = slices.DeleteFunc(d.Links, hideEntry)
	d.Removed = slices.DeleteFunc(d.Removed, hideEntry)
	d.Sources = filterDetailSources(d.Sources, hidden)
	d.Freshness = filterFreshness(d.Freshness, hidden)
	d.Meta = filterDetailMeta(d.Kind, d.Meta, hidden)
}

func filterEvidenceRefs(refs []kbwire.ProjectEvidenceRef, hidden func(kind, id string) bool) []kbwire.ProjectEvidenceRef {
	if len(refs) == 0 {
		return refs
	}
	out := make([]kbwire.ProjectEvidenceRef, 0, len(refs))
	for _, r := range refs {
		if k, id, ok := strings.Cut(r.Ref, "/"); ok && hidden(k, id) {
			continue
		}
		if k, id, ok := strings.Cut(r.SourceID, "/"); ok && hidden(k, id) {
			continue
		}
		out = append(out, r)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func filterFreshness(f *kbwire.ProjectFreshness, hidden func(kind, id string) bool) *kbwire.ProjectFreshness {
	if f == nil || hidden == nil {
		return f
	}
	cp := *f
	cp.Evidence = filterEvidenceRefs(f.Evidence, hidden)
	if len(f.Fields) > 0 {
		cp.Fields = make(map[string]kbwire.ProjectFieldFreshness, len(f.Fields))
		for k, v := range f.Fields {
			if v.Cutoff != nil {
				c := *v.Cutoff
				c.Sources = filterEvidenceRefs(v.Cutoff.Sources, hidden)
				v.Cutoff = &c
			}
			cp.Fields[k] = v
		}
	}
	return &cp
}

func filterDetailSources(sources []kbwire.ProjectSource, hidden func(kind, id string) bool) []kbwire.ProjectSource {
	if len(sources) == 0 {
		return sources
	}
	out := make([]kbwire.ProjectSource, 0, len(sources))
	for _, src := range sources {
		if len(src.Refs) > 0 {
			kept := make([]string, 0, len(src.Refs))
			for _, ref := range src.Refs {
				if k, id, ok := strings.Cut(ref, "/"); ok && hidden(k, id) {
					continue
				}
				kept = append(kept, ref)
			}
			if len(kept) == 0 {
				continue
			}
			src.Refs = kept
			out = append(out, src)
			continue
		}
		if k, id, ok := strings.Cut(src.ID, "/"); ok && hidden(k, id) {
			continue
		}
		out = append(out, src)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func filterDetailMeta(entityKind string, raw json.RawMessage, hidden func(kind, id string) bool) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil || len(obj) == 0 {
		return raw
	}
	changed := false
	for _, field := range []struct{ key, kind string }{
		{"projects", KindProject},
		{"chats", KindChat},
		{"people", KindPerson},
	} {
		if filterMetaStringList(obj, field.key, func(id string) bool { return hidden(field.kind, id) }) {
			changed = true
		}
	}
	if filterMetaRefList(obj, "items", hidden) {
		changed = true
	}
	if where, ok := obj["where"].(string); ok && where != "" && hidden(KindChat, where) {
		delete(obj, "where")
		changed = true
	}
	parentKind := KindProject
	if entityKind == KindTopic {
		parentKind = KindTopic
	}
	if parent, ok := obj["parent"].(string); ok && parent != "" && hidden(parentKind, parent) {
		delete(obj, "parent")
		changed = true
	}
	if mergedInto, ok := obj["merged_into"].(string); ok && mergedInto != "" && hidden(KindProject, mergedInto) {
		delete(obj, "merged_into")
		changed = true
	}
	if excl, ok := obj["excluded"].(map[string]any); ok {
		exclChanged := false
		for _, field := range []struct{ key, kind string }{
			{"projects", KindProject},
			{"chats", KindChat},
			{"people", KindPerson},
		} {
			if filterMetaStringList(excl, field.key, func(id string) bool { return hidden(field.kind, id) }) {
				exclChanged = true
			}
		}
		if filterMetaRefList(excl, "items", hidden) {
			exclChanged = true
		}
		if exclChanged {
			if len(excl) == 0 {
				delete(obj, "excluded")
			}
			changed = true
		}
	}
	if !changed {
		return raw
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return b
}

func filterMetaStringList(m map[string]any, key string, hide func(id string) bool) bool {
	vals, ok := m[key].([]any)
	if !ok {
		return false
	}
	kept := make([]any, 0, len(vals))
	changed := false
	for _, v := range vals {
		if s, ok := v.(string); ok && hide(s) {
			changed = true
			continue
		}
		kept = append(kept, v)
	}
	if !changed {
		return false
	}
	if len(kept) == 0 {
		delete(m, key)
	} else {
		m[key] = kept
	}
	return true
}

func filterMetaRefList(m map[string]any, key string, hidden func(kind, id string) bool) bool {
	return filterMetaStringList(m, key, func(ref string) bool {
		k, id, ok := strings.Cut(ref, "/")
		return ok && hidden(k, id)
	})
}
