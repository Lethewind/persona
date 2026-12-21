package kb

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// IndexFile is the auto-maintained Markdown navigation catalog at the root of the knowledge base directory.
const (
	IndexFile            = "INDEX.md"
	maxIndexReactionRefs = 50
)

// WriteIndex generates or updates INDEX.md from authoritative live project and topic meta.json files on disk.
// Every emitted link is verified to exist on disk, and merged, ignored, or trashed entities are excluded so the
// catalog never accumulates dead links. Returns changed=true when INDEX.md was created or updated.
func (s *Store) WriteIndex() (bool, error) {
	if s.readOnly {
		return false, ErrReadOnly
	}
	request := s.indexRequested.Add(1)
	s.indexMu.Lock()
	defer s.indexMu.Unlock()
	// Cover requests already waiting when this render begins. Requests
	// arriving during the scan need a new pass even if this write succeeds.
	if request <= s.indexWritten {
		return false, nil
	}
	through := s.indexRequested.Load()
	next := []byte(s.renderIndex())
	path := filepath.Join(s.Dir, IndexFile)
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, next) {
		s.indexWritten = through
		return false, nil
	}
	if err := writeFile(path, next); err != nil {
		return false, err
	}
	s.indexWritten = through
	return true, nil
}

// WriteIndex refreshes INDEX.md from authoritative live metadata.
func (e *Engine) WriteIndex() (bool, error) {
	return e.Store.WriteIndex()
}

// syncIndexIfExists refreshes INDEX.md only when it already exists on disk.
func (s *Store) syncIndexIfExists() {
	if s == nil || s.readOnly {
		return
	}
	if _, err := os.Stat(filepath.Join(s.Dir, IndexFile)); err == nil {
		_, _ = s.WriteIndex()
	}
}

// syncIndexIfRelevant refreshes INDEX.md when it already exists or when the store holds live projects or topics.
func (s *Store) syncIndexIfRelevant() {
	if s == nil || s.readOnly {
		return
	}
	if _, err := os.Stat(filepath.Join(s.Dir, IndexFile)); err == nil {
		_, _ = s.WriteIndex()
		return
	}
	for _, p := range s.Projects() {
		if p.Live() && p.Status != "ignored" {
			_, _ = s.WriteIndex()
			return
		}
	}
	for _, t := range s.Topics() {
		if t.Points > 0 {
			_, _ = s.WriteIndex()
			return
		}
	}
	for _, c := range s.Chats() {
		if len(c.ReactionRefs) > 0 {
			_, _ = s.WriteIndex()
			return
		}
	}
}

func (s *Store) renderIndex() string {
	type indexedProject struct {
		p      *Project
		target string
	}
	var projects []indexedProject
	for _, p := range s.Projects() {
		if !p.Live() || p.Status == "ignored" {
			continue
		}
		target := s.verifiedEntityTarget(KindProject, p.Slug)
		if target == "" {
			continue
		}
		projects = append(projects, indexedProject{p: p, target: target})
	}
	sort.SliceStable(projects, func(i, j int) bool {
		a, b := projects[i].p, projects[j].p
		if sa, sb := projectStatusOrder(a.Status), projectStatusOrder(b.Status); sa != sb {
			return sa < sb
		}
		if ia, ib := importanceOrder(a.Importance), importanceOrder(b.Importance); ia != ib {
			return ia < ib
		}
		if a.Relevance != b.Relevance {
			return a.Relevance > b.Relevance
		}
		if !a.Updated.Equal(b.Updated) {
			return a.Updated.After(b.Updated)
		}
		return a.Slug < b.Slug
	})

	type indexedTopic struct {
		t      *Topic
		imp    string
		rel    int
		target string
	}
	var topics []indexedTopic
	for _, t := range s.Topics() {
		if t.Points <= 0 {
			continue
		}
		target := s.verifiedEntityTarget(KindTopic, t.Slug)
		if target == "" {
			continue
		}
		imp, rel := t.Importance, t.Relevance
		if imp == "" && rel == 0 && !t.Locked {
			if di, dr, ok := s.deriveTopicTagging(t); ok {
				imp, rel = di, dr
			}
		}
		topics = append(topics, indexedTopic{t: t, imp: imp, rel: rel, target: target})
	}
	sort.SliceStable(topics, func(i, j int) bool {
		a, b := topics[i], topics[j]
		if a.t.Points != b.t.Points {
			return a.t.Points > b.t.Points
		}
		if a.rel != b.rel {
			return a.rel > b.rel
		}
		if !a.t.Updated.Equal(b.t.Updated) {
			return a.t.Updated.After(b.t.Updated)
		}
		return a.t.Slug < b.t.Slug
	})

	type indexedRef struct {
		chatID   string
		chatName string
		target   string
		stamp    string
		ref      ReactionRef
	}
	var refs []indexedRef
	defaultZone := s.Zone()
	for _, c := range s.Chats() {
		if len(c.ReactionRefs) == 0 {
			continue
		}
		safe := SafeID(c.ID)
		if safe == "" {
			continue
		}
		zone := defaultZone
		if rawZone, zerr := os.ReadFile(s.path(KindChat, c.ID, "messages", zoneFile)); zerr == nil {
			if loaded, lerr := loadZone(strings.TrimSpace(string(rawZone))); lerr == nil {
				zone = loaded
			}
		}
		chatName := escapeIndexLabel(c.Name)
		if chatName == "" {
			chatName = escapeIndexLabel(c.ID)
		}
		for _, ref := range c.ReactionRefs {
			if ref.MessageID == "" || ref.At.IsZero() || len(ref.Reactions) == 0 {
				continue
			}
			localAt := ref.At.In(zone)
			target := KindChat + "/" + safe + "/messages/" + localAt.Format("2006-01-02") + ".md"
			abs := filepath.Join(s.Dir, filepath.FromSlash(target))
			if info, err := os.Lstat(abs); err != nil || !info.Mode().IsRegular() {
				continue
			}
			refs = append(refs, indexedRef{
				chatID:   c.ID,
				chatName: chatName,
				target:   target,
				stamp:    localAt.Format("2006-01-02 15:04"),
				ref:      ref,
			})
		}
	}
	sort.SliceStable(refs, func(i, j int) bool {
		if !refs[i].ref.At.Equal(refs[j].ref.At) {
			return refs[i].ref.At.After(refs[j].ref.At)
		}
		if refs[i].chatID != refs[j].chatID {
			return refs[i].chatID < refs[j].chatID
		}
		return refs[i].ref.MessageID > refs[j].ref.MessageID
	})
	if len(refs) > maxIndexReactionRefs {
		refs = refs[:maxIndexReactionRefs]
	}

	var b strings.Builder
	b.WriteString("# Knowledge Base Index\n\n")
	b.WriteString("<!-- Auto-generated by Persona KB from authoritative meta.json state. Do not edit by hand. -->\n\n")
	b.WriteString("## Projects\n\n")
	if len(projects) == 0 {
		b.WriteString("_None._\n")
	} else {
		for _, item := range projects {
			p := item.p
			label := escapeIndexLabel(p.Name)
			if label == "" {
				label = escapeIndexLabel(p.Slug)
			}
			status := p.Status
			if status == "" {
				status = "active"
			}
			fmt.Fprintf(&b, "- [%s](%s) — %s", label, item.target, status)
			if p.Importance != "" || p.Relevance > 0 {
				fmt.Fprintf(&b, " · %s (%d)", indexImp(p.Importance), p.Relevance)
			}
			if p.OneLine != "" {
				fmt.Fprintf(&b, " · %s", oneLine(p.OneLine))
			}
			b.WriteByte('\n')
		}
	}
	b.WriteString("\n## Topics\n\n")
	if len(topics) == 0 {
		b.WriteString("_None._\n")
	} else {
		for _, item := range topics {
			t := item.t
			label := escapeIndexLabel(t.Name)
			if label == "" {
				label = escapeIndexLabel(t.Slug)
			}
			fmt.Fprintf(&b, "- [%s](%s) — %d pts", label, item.target, t.Points)
			if item.imp != "" || item.rel > 0 {
				fmt.Fprintf(&b, " · %s (%d)", indexImp(item.imp), item.rel)
			}
			if t.Note != "" {
				fmt.Fprintf(&b, " · %s", oneLine(t.Note))
			}
			b.WriteByte('\n')
		}
	}
	if len(refs) > 0 {
		b.WriteString("\n## References\n\n")
		for _, item := range refs {
			rx := escapeIndexLabel(strings.Join(item.ref.Reactions, ", "))
			fmt.Fprintf(&b, "- [%s · %s](%s) — %s", item.chatName, item.stamp, item.target, rx)
			if item.ref.Sender != "" && item.ref.Snippet != "" {
				fmt.Fprintf(&b, " · %s: %s", escapeIndexLabel(oneLine(item.ref.Sender)), escapeIndexLabel(oneLine(item.ref.Snippet)))
			} else if item.ref.Snippet != "" {
				fmt.Fprintf(&b, " · %s", escapeIndexLabel(oneLine(item.ref.Snippet)))
			}
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func (s *Store) verifiedEntityTarget(kind, slug string) string {
	safe := SafeID(slug)
	if safe == "" {
		return ""
	}
	for _, file := range []string{"summary.md", "meta.json"} {
		abs := filepath.Join(s.Dir, kind, safe, file)
		if info, err := os.Lstat(abs); err == nil && info.Mode().IsRegular() {
			return kind + "/" + safe + "/" + file
		}
	}
	return ""
}

func projectStatusOrder(status string) int {
	switch status {
	case "", "active":
		return 0
	case "paused":
		return 1
	case "done":
		return 2
	default:
		return 3
	}
}

func escapeIndexLabel(s string) string {
	s = strings.TrimSpace(strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(s))
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "[", "\\[")
	s = strings.ReplaceAll(s, "]", "\\]")
	return s
}

// extractIndexLinks scans Markdown links [label](target) while honoring backslash escapes
// (\\, \[, \]) so escaped literal bracket syntax inside snippets or labels is not parsed as a link.
func extractIndexLinks(text string) []string {
	var targets []string
	for i := 0; i < len(text); {
		if text[i] == '\\' {
			i += 2
			continue
		}
		if text[i] != '[' {
			i++
			continue
		}
		j := i + 1
		foundClose := false
		for j < len(text) {
			if text[j] == '\\' {
				j += 2
				continue
			}
			if text[j] == '\n' || text[j] == '[' {
				break
			}
			if text[j] == ']' {
				foundClose = true
				break
			}
			j++
		}
		if !foundClose || j+1 >= len(text) || text[j+1] != '(' {
			i++
			continue
		}
		k := j + 2
		for k < len(text) && text[k] != ')' && text[k] != '\n' && text[k] != ' ' && text[k] != '\t' && text[k] != '\r' {
			k++
		}
		if k > j+2 && k < len(text) && text[k] == ')' {
			targets = append(targets, text[j+2:k])
			i = k + 1
			continue
		}
		i++
	}
	return targets
}

func indexImp(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// VerifyIndex inspects every relative Markdown link in INDEX.md and returns a sorted, deduplicated list of broken,
// escaping, or semantically stale links (e.g. pointing to a deleted, merged, or ignored project, or an empty topic).
// Returns fs.ErrNotExist when INDEX.md does not exist.
func (s *Store) VerifyIndex() ([]string, error) {
	raw, err := os.ReadFile(filepath.Join(s.Dir, IndexFile))
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var dead []string
	record := func(target string) {
		if !seen[target] {
			seen[target] = true
			dead = append(dead, target)
		}
	}
	for _, rawTarget := range extractIndexLinks(string(raw)) {
		rawTarget = strings.TrimSpace(rawTarget)
		if rawTarget == "" || strings.HasPrefix(rawTarget, "#") ||
			strings.HasPrefix(rawTarget, "http://") || strings.HasPrefix(rawTarget, "https://") ||
			strings.HasPrefix(rawTarget, "mailto:") {
			continue
		}
		target, _, _ := strings.Cut(rawTarget, "#")
		clean := filepath.ToSlash(filepath.Clean(target))
		if clean == "" || clean == "." || clean == ".." || strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "../") {
			record(rawTarget)
			continue
		}
		abs := filepath.Join(s.Dir, filepath.FromSlash(clean))
		if !pathWithinDir(abs, s.Dir) {
			record(rawTarget)
			continue
		}
		info, err := os.Lstat(abs)
		if err != nil || !info.Mode().IsRegular() {
			record(rawTarget)
			continue
		}
		parts := strings.Split(clean, "/")
		switch parts[0] {
		case KindProject:
			if len(parts) < 2 {
				record(rawTarget)
				continue
			}
			p, ok := s.Project(parts[1])
			if !ok || !p.Live() || p.Status == "ignored" {
				record(rawTarget)
			}
		case KindTopic:
			if len(parts) < 2 {
				record(rawTarget)
				continue
			}
			t, ok := s.Topic(parts[1])
			if !ok || t.Points <= 0 {
				record(rawTarget)
			}
		case KindChat:
			if len(parts) < 2 {
				record(rawTarget)
				continue
			}
			if c, ok := s.Chat(parts[1]); !ok || len(c.ReactionRefs) == 0 {
				record(rawTarget)
			}
		}
	}
	sort.Strings(dead)
	return dead, nil
}

// VerifyIndex verifies that INDEX.md has zero broken or stale entity links.
func (e *Engine) VerifyIndex() ([]string, error) {
	return e.Store.VerifyIndex()
}

// OrphanChatDirs returns sorted directory names under chats/ that lack a meta.json file (such as incomplete
// sync-repair remnants).
func (s *Store) OrphanChatDirs() []string {
	entries, err := os.ReadDir(filepath.Join(s.Dir, KindChat))
	if err != nil {
		return nil
	}
	var orphans []string
	for _, e := range entries {
		if !e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		_, err := os.Lstat(filepath.Join(s.Dir, KindChat, e.Name(), "meta.json"))
		if errors.Is(err, fs.ErrNotExist) {
			orphans = append(orphans, e.Name())
		}
	}
	sort.Strings(orphans)
	return orphans
}
