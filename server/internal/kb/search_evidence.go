package kb

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// A selected hit grants neither its metadata nor the inputs of a join.
type searchEvidence struct {
	e       *Engine
	ctx     context.Context // nil in the line scan, which stops between files
	deny    func(string) bool
	skips   []func(string) bool
	catalog func() map[string]kbwire.ProjectSource
}

func (v searchEvidence) scopedJoin(kind string) bool {
	return (v.deny != nil || len(v.skips) != 0) && (kind == KindTopic || kind == KindProject)
}

// Check and decode the same snapshot, including for a path-only filter.
func (v searchEvidence) read(kind, id string, out any) bool {
	if id == "" || SafeID(id) != id {
		return false
	}
	p := v.e.Store.entityPath(kind, id)
	rel, err := filepath.Rel(v.e.Store.Dir, p)
	if err != nil || v.deny != nil && v.deny(filepath.ToSlash(rel)) {
		return false
	}
	raw, ok, err := readRegularFileStrict(p)
	if !ok || err != nil {
		return false
	}
	raw = searchableReplayText(p, raw)
	return visibleSearchMetadata(rel, string(raw), v.skips) != "" && json.Unmarshal(raw, out) == nil
}

func (v searchEvidence) entry(kind, id string) (Entry, bool) {
	if kind == KindTopic {
		var t Topic
		if !v.read(kind, id, &t) || t.Slug != id || t.Points <= 0 {
			return Entry{}, false
		}
		en := topicEntry(&t)
		// writeTopic also persists inferred scores. Locking one field
		// does not establish how the other value was obtained.
		projects, chats, ok := v.topicInputs(&t)
		if !ok {
			en.Importance, en.Relevance = "", 0
		} else if !t.Locked && en.Importance == "" && en.Relevance == 0 {
			en.Importance, en.Relevance, _ = topicScore(&t, projects, chats)
		}
		return en, true
	}
	var p Project
	if !v.read(kind, id, &p) || p.Slug != id || !p.Live() {
		return Entry{}, false
	}
	return v.project(&p), true
}

func (v searchEvidence) topicInputs(t *Topic) (int, int, bool) {
	var projects, chats int
	for _, id := range t.Projects {
		var p Project
		if !v.read(KindProject, id, &p) || p.Slug != id {
			return 0, 0, false
		}
		if p.Live() && p.Status != "ignored" {
			projects = max(projects, p.Relevance)
		}
	}
	for _, id := range t.Chats {
		var c Chat
		if !v.read(KindChat, id, &c) || c.ID != id {
			return 0, 0, false
		}
		chats = max(chats, c.Relevance)
	}
	return projects, chats, true
}

// A canonical URL may also identify a chat not explicitly linked by ID.
func (v searchEvidence) visibleCatalog() map[string]kbwire.ProjectSource {
	// Built for this reader only: the store's shared catalog spans every chat.
	var chats []chatFacts
	for _, id := range v.e.Store.IDs(KindChat) {
		if v.ctx != nil && v.ctx.Err() != nil {
			return nil
		}
		var c Chat
		if v.read(KindChat, id, &c) && c.ID == id {
			chats = append(chats, chatFactsFrom(&c))
		}
	}
	return sourceCatalogFrom(chats)
}

func (v searchEvidence) project(p *Project) Entry {
	chats := map[string]*Chat{}
	complete := true
	for _, id := range p.Chats {
		var c Chat
		if !v.read(KindChat, id, &c) || c.ID != id {
			complete = false
			continue
		}
		chats[id] = &c
	}
	items := map[string]*Item{}
	// resolveProjectSources normally keeps missing references as bare IDs.
	// Do not pass such references to it for a restricted reader.
	links := *p
	links.Items = nil
	links.Moments = nil
	for _, ref := range p.Items {
		k, id, ok := strings.Cut(ref, "/")
		var it Item
		if !ok || !v.item(k, id, &it) {
			continue
		}
		it.Kind = k
		it.normalizeBody()
		items[ref] = &it
		links.Items = append(links.Items, ref)
	}
	sources := resolveProjectSources(&links, v.catalog,
		func(id string) (chatFacts, bool) {
			c, ok := chats[id]
			if !ok {
				return chatFacts{}, false
			}
			return chatFactsFrom(c), true
		},
		func(k, id string) (*Item, bool) { it, ok := items[k+"/"+id]; return it, ok })
	var freshness *kbwire.ProjectFreshness
	if complete && v.freshnessVisible(p, chats) {
		freshness, _ = v.e.projectFreshness(p, v.e.Store.Summary(KindProject, p.Slug))
	}
	return projectListEntry(p, sources, freshness)
}

// Historical cutoffs, memory and moment metadata are not covered by
// searchable paths. Do not infer their visibility from the project.
func projectLinksCurrent(p *Project) bool {
	if len(p.Moments) != 0 {
		return false
	}
	for _, rec := range p.FieldCoverage {
		if rec.Cutoff != nil && len(rec.Cutoff.Sources) != 0 {
			return false
		}
	}
	return true
}

func (v searchEvidence) freshnessVisible(p *Project, chats map[string]*Chat) bool {
	if !projectLinksCurrent(p) {
		return false
	}
	if _, err := os.Lstat(v.e.Store.path(KindProject, p.Slug, "memory.jsonl")); !os.IsNotExist(err) {
		return false
	}
	for id, c := range chats {
		if !v.text(KindChat+"/"+id+"/summary.md") || c.Pending > 0 && v.deny != nil && v.deny(KindChat+"/"+id+"/messages") {
			return false
		}
	}
	dir := KindProject + "/" + p.Slug + "/"
	return v.text(dir+"summary.md") && v.text(dir+"log.md")
}

// A missing optional file contributes no evidence. A denied or unreadable
// file is different: its contribution cannot be verified.
func (v searchEvidence) text(rel string) bool {
	if v.deny != nil && v.deny(rel) {
		return false
	}
	path := filepath.Join(v.e.Store.Dir, rel)
	raw, ok, err := readRegularFileStrict(path)
	if err != nil {
		return false
	}
	if ok && len(v.skips) > 0 {
		for line := range strings.SplitSeq(string(searchableReplayText(path, raw)), "\n") {
			if lineSkipped(line, v.skips) {
				return false
			}
		}
	}
	return true
}

func (v searchEvidence) item(kind, id string, it *Item) bool {
	return slices.Contains([]string{KindDoc, KindMeeting, KindEvent}, kind) && v.read(kind, id, it) && it.ID == id && (it.Kind == "" || it.Kind == kind)
}

// A line in a JSON record can contain several references. Omit the raw
// record if the links cannot be checked, without synthesizing new lines.
func (s *tieredScan) linkedTextVisible(rel, raw string) bool {
	if s.skipPath == nil && len(s.skips) == 0 || !strings.HasSuffix(rel, "/meta.json") {
		return true
	}
	v := searchEvidence{e: s.engine, deny: s.skipPath, skips: s.skips}
	kind, _, ok := entryOf(rel)
	if !ok || !v.scopedJoin(kind) {
		return true
	}
	if kind == KindTopic {
		var t Topic
		if json.Unmarshal([]byte(raw), &t) != nil {
			return false
		}
		_, _, visible := v.topicInputs(&t)
		return visible
	}
	var p Project
	if json.Unmarshal([]byte(raw), &p) != nil || !projectLinksCurrent(&p) {
		return false
	}
	for _, id := range p.Chats {
		var c Chat
		if !v.read(KindChat, id, &c) || c.ID != id {
			return false
		}
	}
	for _, ref := range p.Items {
		k, id, ok := strings.Cut(ref, "/")
		if !ok || !v.item(k, id, &Item{}) {
			return false
		}
	}
	return true
}
