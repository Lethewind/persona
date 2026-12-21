package kb

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
)

// Forgotten names removed entities so callers can delete their index rows too.
type Forgotten struct {
	Chats, People, Projects []string // Projects: changed associations, marked dirty
	Posts                   []string
	Items                   map[string][]string // kind -> ids
}

// ForgetSource removes a connector's archived entities and their associations.
// archiveSources contains only legacy source names unambiguously owned by this
// connector. Explicit ownership takes precedence over names and ID prefixes.
// Callers stop collection first, including any in-flight source reads.
func (e *Engine) ForgetSource(source string, archiveSources ...string) (Forgotten, error) {
	return e.ForgetSourceWithIndex(source, archiveSources, nil)
}

// ForgetSourceWithIndex removes derived index rows while the canonical files
// still identify them, so a failed index write can be retried.
func (e *Engine) ForgetSourceWithIndex(source string, archiveSources []string, unindex func(string, []string) error) (Forgotten, error) {
	if e.Store.ReadOnly() {
		return Forgotten{}, ErrReadOnly
	}
	sources := append([]string{source}, archiveSources...)
	for _, name := range sources {
		if name == "" || SafeID(name) != name {
			return Forgotten{}, fmt.Errorf("invalid archive source %q", name)
		}
	}
	defer e.Store.SearchIndexPurge() // what is forgotten leaves the search index at its next update
	e.Store.applyMu.Lock()
	defer e.Store.applyMu.Unlock()
	e.Store.ingestMu.Lock()
	defer e.Store.ingestMu.Unlock()
	e.Store.chatMu.Lock()
	defer e.Store.chatMu.Unlock()
	if err := e.Store.recoverIngests(); err != nil {
		return Forgotten{}, err
	}
	out := Forgotten{Items: map[string][]string{}}
	owned := func(owner, name, id string) bool {
		if owner != "" {
			return owner == source
		}
		return slices.Contains(sources, name) && strings.HasPrefix(id, name+"-")
	}
	names := map[string]bool{}
	chats := e.Store.Chats()
	for _, c := range chats {
		if owned(c.Connector, c.Source, c.ID) {
			out.Chats = append(out.Chats, c.ID)
			names[c.Name] = true
		}
	}
	// Old timeline lines carry a display name rather than a chat ID. A shared
	// name cannot safely identify the connector that wrote the line.
	for _, c := range chats {
		if !slices.Contains(out.Chats, c.ID) {
			delete(names, c.Name)
		}
	}
	for _, p := range e.Store.People() {
		if owned(p.Connector, p.Source, p.ID) {
			out.People = append(out.People, p.ID)
		} else {
			_, _, err := e.Store.updatePerson(p.ID, true, nil, func(p *Person) bool {
				kept := slices.DeleteFunc(slices.Clone(p.Chats), func(id string) bool { return slices.Contains(out.Chats, id) })
				removed := len(p.Excluded["chats"])
				taggingInclude(&p.Tagging, "chats", out.Chats...) // the chats the user had removed go with them
				if len(kept) == len(p.Chats) && len(p.Excluded["chats"]) == removed {
					return false
				}
				p.Chats = kept
				return true
			})
			if err != nil {
				return out, err
			}
		}
	}
	for _, c := range chats {
		if slices.Contains(out.Chats, c.ID) {
			continue
		}
		kept := slices.DeleteFunc(slices.Clone(c.People), func(id string) bool { return slices.Contains(out.People, id) })
		removed := len(c.Excluded["people"])
		taggingInclude(&c.Tagging, "people", out.People...)
		if len(kept) != len(c.People) || len(c.Excluded["people"]) != removed {
			c.People = kept
			if err := e.Store.putEntity(KindChat, c.ID, c, &c.Tagging, true); err != nil {
				return out, err
			}
		}
	}
	itemKeys := map[string]bool{}
	for _, kind := range []string{KindDoc, KindMeeting, KindEvent} {
		for _, it := range e.Store.Items(kind) {
			if it.Source == source || (it.Source == "" && slices.Contains(out.Chats, it.Where)) {
				out.Items[kind] = append(out.Items[kind], it.ID)
				itemKeys[kind+"/"+SafeID(it.ID)] = true
			} else if slices.Contains(out.Chats, it.Where) {
				it.Where = ""
				if err := e.Store.PutItem(it); err != nil {
					return out, err
				}
			}
		}
	}
	for _, post := range e.Store.MomentPosts() {
		if post.Source == source {
			out.Posts = append(out.Posts, post.ID)
		}
	}
	goneMoment := func(m ProjectMoment) bool { return slices.Contains(out.Posts, m.ID) }
	var cut []string // projects whose timeline lost lines
	var changedProjects []*Project
	for _, p := range e.Store.Projects() {
		before := entityMap(p)
		p.Chats = slices.DeleteFunc(slices.Clone(p.Chats), func(id string) bool { return slices.Contains(out.Chats, id) })
		p.People = slices.DeleteFunc(slices.Clone(p.People), func(id string) bool { return slices.Contains(out.People, id) })
		p.Items = slices.DeleteFunc(slices.Clone(p.Items), func(id string) bool { return itemKeys[id] })
		taggingInclude(&p.Tagging, "chats", out.Chats...)
		taggingInclude(&p.Tagging, "people", out.People...)
		taggingInclude(&p.Tagging, "items", slices.Collect(maps.Keys(itemKeys))...)
		p.Moments = slices.DeleteFunc(slices.Clone(p.Moments), goneMoment)
		if m := p.Merge; m != nil {
			m.Chats = slices.DeleteFunc(m.Chats, func(id string) bool { return slices.Contains(out.Chats, id) })
			m.People = slices.DeleteFunc(m.People, func(id string) bool { return slices.Contains(out.People, id) })
			m.Items = slices.DeleteFunc(m.Items, func(id string) bool { return itemKeys[id] })
			m.Moments = slices.DeleteFunc(m.Moments, func(id string) bool { return slices.Contains(out.Posts, id) })
			m.Evicted = slices.DeleteFunc(m.Evicted, goneMoment)
			m.Moved = slices.DeleteFunc(m.Moved, func(key string) bool {
				k, id, _ := strings.Cut(key, "/")
				return itemKeys[key] || k == KindChat && slices.Contains(out.Chats, id) || k == KindPerson && slices.Contains(out.People, id)
			})
		}
		judged := e.Store.judged(p.Slug)
		judgedChanged := false
		for _, id := range out.Posts {
			if _, ok := judged[id]; ok {
				delete(judged, id)
				judgedChanged = true
			}
		}
		if judgedChanged {
			if err := writeJSON(e.Store.judgedPath(p.Slug), judged); err != nil {
				return out, err
			}
		}
		if reflect.DeepEqual(before, entityMap(p)) {
			continue
		}
		if slices.ContainsFunc(e.Store.timeline(p.Slug), func(line string) bool { return forgottenLogLine(line, names) }) {
			cut = append(cut, p.Slug)
		}
		changedProjects = append(changedProjects, p)
	}
	if err := e.forgetTrash(out.Chats, out.People, out.Posts, itemKeys, names); err != nil {
		return out, err
	}
	// Knowledge points from the forgotten chats, or from timeline lines that were theirs, go too (topics.go).
	topics, err := e.forgetTopicSources(out.Chats, cut, unindex)
	if len(topics) > 0 {
		out.Items[KindTopic] = topics
	}
	if err != nil {
		return out, err
	}
	for _, p := range changedProjects {
		// Keep the associations until their dependent timeline and topic
		// work is done. A retry can then still find an unfinished project.
		if err := e.Store.dropLogLines(p.Slug, names); err != nil {
			return out, err
		}
		// Forgetting is the owner's request: the summary that may still hold what was forgotten is rewritten at the
		// next round, not at the end of the rewrite cooldown (pacing.go).
		p.askRewrite()
		if err := e.Store.putEntity(KindProject, p.Slug, p, &p.Tagging, true); err != nil {
			return out, err
		}
		out.Projects = append(out.Projects, p.Slug)
	}
	if unindex != nil {
		for _, entry := range []struct {
			kind string
			ids  []string
		}{{KindChat, out.Chats}, {KindPerson, out.People}} {
			if err := unindex(entry.kind, entry.ids); err != nil {
				return out, err
			}
		}
		for kind, ids := range out.Items {
			if kind != KindTopic {
				if err := unindex(kind, ids); err != nil {
					return out, err
				}
			}
		}
	}
	var forgottenChats, forgottenPeople []string
	var syncIndex bool
	defer func() {
		for _, id := range forgottenChats {
			e.Store.noteCommunicationStyle(KindChat, id, false)
		}
		for _, id := range forgottenPeople {
			e.Store.noteCommunicationStyle(KindPerson, id, false)
		}
		if syncIndex {
			e.Store.syncIndexIfExists()
		}
	}()
	if len(out.Posts) > 0 {
		defer e.Store.invalidatePrompt()
	}
	e.Store.metaMu.Lock()
	defer e.Store.metaMu.Unlock()
	for _, id := range out.Chats {
		if err := removeForgottenFile(e.Store.historyStatePath(id)); err != nil {
			return out, err
		}
		if err := os.RemoveAll(e.Store.path(KindChat, id)); err != nil {
			return out, err
		}
		e.Store.invalidatePrompt()
		e.Store.meta.drop(e.Store.path(KindChat, id, "meta.json"))
		forgottenChats = append(forgottenChats, id)
	}
	for _, id := range out.People {
		if err := os.RemoveAll(e.Store.path(KindPerson, id)); err != nil {
			return out, err
		}
		forgottenPeople = append(forgottenPeople, id)
	}
	for kind, ids := range out.Items {
		for _, id := range ids {
			path := e.Store.entityPath(kind, id)
			if err := removeForgottenFile(path); err != nil {
				return out, err
			}
			if kind == KindDoc || kind == KindMeeting || kind == KindEvent {
				e.Store.itemMeta.drop(path)
			}
		}
	}
	for _, id := range out.Posts {
		for _, ext := range []string{".md", ".json"} {
			if err := removeForgottenFile(filepath.Join(e.Store.momentsDir(), SafeID(id)+ext)); err != nil {
				return out, err
			}
		}
	}
	if _, err := os.Stat(e.Store.momentsDir()); err == nil {
		// Rebuild on retries too: post files may already be gone after an
		// earlier attempt failed while replacing the index.
		if _, err := e.Store.WriteMomentIndex(); err != nil {
			return out, err
		}
	}
	for _, name := range sources {
		if err := removeForgottenFile(filepath.Join(e.Store.Dir, "cursors", name+".json")); err != nil {
			return out, err
		}
		// Preserve import states for explicitly owned chats of another connector.
		remaining := false
		for _, c := range chats {
			if c.Source == name && !slices.Contains(out.Chats, c.ID) {
				remaining = true
				break
			}
		}
		if !remaining {
			if err := e.Store.forgetHistory(name); err != nil {
				return out, err
			}
		}
	}
	if err := e.Store.forgetSelect(source); err != nil {
		return out, err
	}
	_, skipped, relationErr := e.Store.RemoveRelationsBySourceRecover(true, sources...)
	e.noteRelationRecovery(skipped, relationErr)
	relationRefs := make([]string, 0, len(out.People)+len(out.Items[KindTopic]))
	for _, id := range out.People {
		relationRefs = append(relationRefs, KindPerson+"/"+id)
	}
	for _, id := range out.Items[KindTopic] {
		relationRefs = append(relationRefs, KindTopic+"/"+id)
	}
	_, skipped, relationErr = e.Store.RemoveEntityRelationsRecover(relationRefs, true)
	e.noteRelationRecovery(skipped, relationErr)
	if len(out.Chats) > 0 {
		e.Store.sweepAttachmentPoolFromAllChatsLocked()
	}
	if len(out.Chats) > 0 || len(out.Projects) > 0 || len(out.Items[KindTopic]) > 0 {
		syncIndex = true
	}
	return out, nil
}

func removeForgottenFile(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func forgottenLogLine(line string, names map[string]bool) bool {
	rest, ok := strings.CutPrefix(line, "- ")
	if !ok {
		return false
	}
	parts := strings.SplitN(rest, " · ", 3)
	return len(parts) == 3 && names[parts[1]]
}

// dropLogLines rewrites a project's timeline without the lines from forgotten sources.
func (s *Store) dropLogLines(slug string, names map[string]bool) (err error) {
	s.lockArchive()
	defer func() {
		s.unlockArchive()
		if err == nil {
			s.notify(KindProject, slug, "log")
		}
	}()
	if _, err := s.settleLogLocked(slug); err != nil {
		return err
	}
	p := s.path(KindProject, slug, "log.md")
	raw, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	lines := strings.SplitAfter(string(raw), "\n")
	kept := slices.DeleteFunc(lines, func(line string) bool { return forgottenLogLine(line, names) })
	return archiveWrite(p, []byte(strings.Join(kept, "")))
}
