package kb

// Topics: the knowledge points curation (docs/assistant/knowledge.md "Topics"). Durable knowledge (concepts, decisions,
// practices, pitfalls, facts, open questions) is pulled out of the projects' timelines and the chats' summaries
// (topic_distill.go) and filed by subject: a topic (a system, a product, an area) holds points under subtopics, at any
// depth, merged into it by the model one edit at a time (topic_merge.go). A topic may sit under another topic, its
// parent (topic_tree.go); organizing passes arrange the tree and the subtopics through topic_organize.go.
//
// On disk, topics/<slug>/:
//   - meta.json: the Topic (name, one line, aliases, counts, the entries its points came from, tagging);
//   - points.json: the points and the candidates waiting to be merged (bookkeeping: not searched, written only here);
//   - summary.md: the points as Markdown, written from points.json after every change (what search and the assistant read).

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

const KindTopic = "topics"

type (
	TopicPoint  = kbwire.TopicPoint
	TopicSource = kbwire.TopicSource
)

// The kinds of knowledge points.
var topicPointKinds = []string{"concept", "decision", "practice", "pitfall", "fact", "question"}

const (
	topicPointsFile = "points.json"
	// maxTopicPoints: a topic keeps at most this many points; the merge is asked to stay under it and, past a margin,
	// the oldest go (topic_merge.go).
	maxTopicPoints = 300
	// maxTopicLinks: at most this many projects and chats a topic names as where its points came from.
	maxTopicLinks  = 30
	topicTextRunes = 200
	topicPathRunes = 40
	// topicPathTotalRunes: a point's whole subtopic path stays under this many runes. Depth itself is not limited
	// (past SuggestedTreeDepth the apps only show a hint); this guards against a model writing a runaway path.
	topicPathTotalRunes = 400
)

// Topic is a subject knowledge points are filed under.
type Topic struct {
	Slug string `json:"slug"`
	Name string `json:"name"`
	// Note: one line on what the topic is (the merge writes it; a hand edit locks it).
	Note    string   `json:"note,omitempty"`
	Aliases []string `json:"aliases,omitempty"`
	// Parent: the slug of the topic this one sits under ("" at the top level): the user's, or an organizing pass's
	// (topic_tree.go, topic_organize.go).
	Parent string `json:"parent,omitempty"`
	Points int    `json:"points"` // how many points points.json holds
	// Projects and Chats: the entries the points came from (most points first), shown as the topic's links.
	Projects      []string  `json:"projects,omitempty"`
	Chats         []string  `json:"chats,omitempty"`
	Dirty         bool      `json:"dirty,omitempty"` // has candidates not merged yet
	SummaryOrigin string    `json:"summary_origin,omitempty"`
	Created       time.Time `json:"created"`
	Updated       time.Time `json:"updated"`
	// Waiting and WaitingSince: how many candidates wait for the merge, and since when the oldest of them has (the
	// merge's batch rule, pacing.go). Zero on a topic written before them: its candidates are merged as before.
	Waiting      int       `json:"waiting,omitempty"`
	WaitingSince time.Time `json:"waiting_since,omitempty"`
	Tagging
}

// topicFile is points.json: the points, the next point number, and the candidates the distill step filed here.
type topicFile struct {
	Next    int          `json:"next"`
	Points  []TopicPoint `json:"points"`
	Pending []TopicPoint `json:"pending,omitempty"`
}

func (s *Store) Topic(slug string) (*Topic, bool) {
	var t Topic
	ok, err := readJSON(s.path(KindTopic, slug, "meta.json"), &t)
	if !ok || err != nil || t.Slug == "" {
		return nil, false
	}
	t.Persisted = true
	return &t, true
}

func (s *Store) Topics() []*Topic {
	out, _ := s.TopicsContext(context.Background())
	return out
}

// TopicsContext lists topics with cancellation between metadata files.
func (s *Store) TopicsContext(ctx context.Context) ([]*Topic, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ids, _ := s.entityIDs(KindTopic)
	var out []*Topic
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if strings.HasPrefix(id, ".") { // the organizing log (topic_organize_log.go) is no topic; SafeID would read ".organize" as "organize"
			continue
		}
		if t, ok := s.Topic(id); ok {
			out = append(out, t)
		}
	}
	return out, nil
}

// topicFile reads a topic's points.json (empty when it has none yet). Callers hold topicMu.
func (s *Store) topicFile(slug string) (topicFile, error) {
	var f topicFile
	if _, err := readJSON(s.path(KindTopic, slug, topicPointsFile), &f); err != nil {
		return topicFile{}, err
	}
	return f, nil
}

// TopicPoints are a topic's points, as stored.
func (s *Store) TopicPoints(slug string) []TopicPoint {
	s.topicMu.Lock()
	defer s.topicMu.Unlock()
	f, _ := s.topicFile(slug)
	return f.Points
}

// writeTopic writes a topic's points.json, its summary.md from the points, and its meta.json with the counts and the
// links the points give, in that order (the points are the record). Callers hold topicMu; t is the topic as the
// caller read it, its user-held fields kept by putEntity.
func (s *Store) writeTopic(t *Topic, f topicFile, now time.Time) error {
	if f.Points == nil {
		f.Points = []TopicPoint{}
	}
	raw, err := json.MarshalIndent(f, "", " ")
	if err != nil {
		return err
	}
	if err := writeFile(s.path(KindTopic, t.Slug, topicPointsFile), append(raw, '\n')); err != nil {
		return err
	}
	if err := s.writeTopicSummary(t, f.Points); err != nil {
		return err
	}
	t.Points = len(f.Points)
	t.Projects, t.Chats = topicLinks(f.Points)
	t.Dirty = len(f.Pending) > 0
	// The oldest candidate's time stays while any wait: a merge that takes the oldest batch leaves newer ones, so the
	// rest is merged at the oldest's wait at the latest, never later.
	switch t.Waiting = len(f.Pending); {
	case t.Waiting == 0:
		t.WaitingSince = time.Time{}
	case t.WaitingSince.IsZero():
		t.WaitingSince = now
	}
	t.SummaryOrigin = OriginAgent
	t.Updated = now
	if t.Created.IsZero() {
		t.Created = now
	}
	if !t.Locked {
		if imp, rel, ok := s.deriveTopicTagging(t); ok {
			t.Importance, t.Relevance, t.TaggedAt = imp, rel, now
		}
	}
	return s.putEntity(KindTopic, t.Slug, t, &t.Tagging, false)
}

// writeTopicSummary writes summary.md from the points when it changes.
func (s *Store) writeTopicSummary(t *Topic, points []TopicPoint) error {
	path := s.path(KindTopic, t.Slug, "summary.md")
	next := topicSummary(t, points)
	if old, _ := os.ReadFile(path); string(old) == next {
		return nil
	}
	if err := writeFile(path, []byte(next)); err != nil {
		return err
	}
	s.notify(KindTopic, t.Slug, "summary")
	return nil
}

// topicLinks are the projects and chats the points came from, those with the most points first.
func topicLinks(points []TopicPoint) (projects, chats []string) {
	count := map[string]int{}
	for _, p := range points {
		for _, src := range p.Sources {
			count[src.Kind+"/"+src.ID]++
		}
	}
	keys := make([]string, 0, len(count))
	for k := range count {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if count[keys[i]] != count[keys[j]] {
			return count[keys[i]] > count[keys[j]]
		}
		return keys[i] < keys[j]
	})
	for _, k := range keys {
		kind, id, _ := strings.Cut(k, "/")
		switch {
		case kind == KindProject && len(projects) < maxTopicLinks:
			projects = append(projects, id)
		case kind == KindChat && len(chats) < maxTopicLinks:
			chats = append(chats, id)
		}
	}
	return projects, chats
}

// topicSummary is a topic's summary.md: its one line, then its points, those without a subtopic first, then each
// subtopic (in the order it first comes) with its own points before its own subtopics', at any depth. A first-level
// subtopic is "## a", a second-level one "### a / b", deeper ones "#### a / b / c…" with the whole path, so the
// headings stop at four marks however deep the path goes.
func topicSummary(t *Topic, points []TopicPoint) string {
	type node struct {
		path   []string
		points []TopicPoint
		kids   []*node
		at     map[string]*node
	}
	root := &node{at: map[string]*node{}}
	for _, p := range points {
		n := root
		for i, name := range p.Path {
			next, ok := n.at[name]
			if !ok {
				next = &node{path: p.Path[:i+1], at: map[string]*node{}}
				n.at[name] = next
				n.kids = append(n.kids, next)
			}
			n = next
		}
		n.points = append(n.points, p)
	}
	var groups []prompts.KBTopicGroup
	if len(root.points) > 0 {
		groups = append(groups, prompts.KBTopicGroup{Points: root.points})
	}
	var walk func(n *node)
	walk = func(n *node) {
		marks := strings.Repeat("#", min(len(n.path)+1, 4))
		groups = append(groups, prompts.KBTopicGroup{Heading: marks + " " + strings.Join(n.path, " / "), Points: n.points})
		for _, k := range n.kids {
			walk(k)
		}
	}
	for _, k := range root.kids {
		walk(k)
	}
	return prompts.RenderKBTopicSummary(prompts.KBTopicSummary{Name: t.Name, Note: t.Note, Groups: groups})
}

// findTopic matches a name against the topics' names and aliases, as projects are matched (normName: case and
// punctuation do not count). A name copied in the shown form ("Name（alias1、alias2）") falls back to displayBases
// just like FindProject (#5824).
func (s *Store) findTopic(name string, topics []*Topic) *Topic {
	if t := findTopicExact(name, topics); t != nil {
		return t
	}
	for _, base := range displayBases(name) {
		if tooGenericAlias(normName(base)) {
			break
		}
		if t := findTopicExact(base, topics); t != nil {
			return t
		}
	}
	return nil
}

func findTopicExact(name string, topics []*Topic) *Topic {
	key := normName(name)
	if key == "" {
		return nil
	}
	for _, t := range topics {
		if normName(t.Name) == key || normName(t.Slug) == key {
			return t
		}
	}
	for _, t := range topics {
		for _, a := range t.Aliases {
			if normName(a) == key {
				return t
			}
		}
	}
	return nil
}

// newTopicSlug is the slug for a new topic named name, not taken by another.
func (s *Store) newTopicSlug(name string) string {
	base := Slug(name)
	if base == "" {
		return ""
	}
	slug := base
	for i := 2; ; i++ {
		if _, err := os.Stat(s.path(KindTopic, slug)); os.IsNotExist(err) {
			return slug
		}
		slug = base + "-" + strconv.Itoa(i)
	}
}

// cleanTopicPoint is a point as the model wrote it, checked: a known kind, text, a path of at most two short names.
func cleanTopicPoint(p TopicPoint) (TopicPoint, bool) {
	p.Kind = strings.ToLower(strings.TrimSpace(p.Kind))
	if !slices.Contains(topicPointKinds, p.Kind) {
		return TopicPoint{}, false
	}
	p.Text = clipRunes(p.Text, topicTextRunes)
	if p.Text == "" {
		return TopicPoint{}, false
	}
	p.Why = clipRunes(p.Why, topicTextRunes)
	p.Path = cleanTopicPath(p.Path)
	if _, err := time.Parse("2006-01-02", p.When); err != nil {
		p.When = ""
	}
	return p, true
}

// cleanTopicPath keeps a point's subtopic path at any depth, each level clipped to topicPathRunes and blank levels
// dropped; levels past topicPathTotalRunes in all are dropped, the point staying at the deepest level that fits.
func cleanTopicPath(path []string) []string {
	var out []string
	total := 0
	for _, x := range path {
		if x = clipRunes(x, topicPathRunes); x != "" {
			if total += utf8.RuneCountInString(x); total > topicPathTotalRunes {
				break
			}
			out = append(out, x)
		}
	}
	return out
}

// mergeSources adds the sources of from to into, one per entry, keeping the latest day.
func mergeSources(into []TopicSource, from ...TopicSource) []TopicSource {
	for _, src := range from {
		i := slices.IndexFunc(into, func(x TopicSource) bool { return x.Kind == src.Kind && x.ID == src.ID })
		switch {
		case i < 0:
			into = append(into, src)
		case src.Day > into[i].Day:
			into[i].Day = src.Day
		}
	}
	return into
}

// topicEntry is a topic as lists show it: Extra is how many points it holds.
func topicEntry(t *Topic) Entry {
	en := Entry{Kind: KindTopic, ID: t.Slug, Name: t.Name, OneLine: t.Note, Importance: t.Importance, Relevance: t.Relevance,
		Tags: t.Tags, Updated: t.Updated, Extra: strconv.Itoa(t.Points)}
	sens, cat := SensitivityOfTagging(t.Tagging)
	applyEntrySensitivity(&en, sens, cat)
	return en
}

// listTopics are the topics that hold points, those with the most first (they have no importance of their own).
func (e *Engine) listTopics(has func([]string) bool) []Entry {
	out, _ := e.listTopicsContext(context.Background(), has)
	return out
}

func (e *Engine) listTopicsContext(ctx context.Context, has func([]string) bool) ([]Entry, error) {
	topics, err := e.Store.TopicsContext(ctx)
	if err != nil {
		return nil, err
	}
	var kept []*Topic
	for _, t := range topics {
		if t.Points > 0 && has(t.Tags) {
			kept = append(kept, t)
		}
	}
	sort.SliceStable(kept, func(i, j int) bool {
		if kept[i].Points != kept[j].Points {
			return kept[i].Points > kept[j].Points
		}
		return kept[i].Updated.After(kept[j].Updated)
	})
	out := make([]Entry, 0, len(kept))
	for _, t := range kept {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entry := topicEntry(t)
		if entry.Importance == "" && entry.Relevance == 0 && !t.Locked {
			if imp, rel, ok := e.Store.deriveTopicTagging(t); ok {
				entry.Importance, entry.Relevance = imp, rel
			}
		}
		out = append(out, entry)
	}
	return out, nil
}

// forgetTopicSources takes deleted sources out of the knowledge points: the forgotten chats, and the timelines of the
// projects that lost lines to the forgetting (a point does not say which line it came from, so every point of such a
// project's timeline loses it; the project's mark goes back to zero and what is left of its timeline is distilled
// again). A point or candidate left with no source goes, and a topic left with neither is removed, unless it is held as
// a group (topic_organize_group.go), which stays with nothing in it; the slug of a topic removed is returned so its
// index row goes too. Callers hold neither topicMu nor metaMu.
func (e *Engine) forgetTopicSources(chats, projects []string, unindex func(string, []string) error) ([]string, error) {
	if len(chats) == 0 && len(projects) == 0 {
		return nil, nil
	}
	s := e.Store
	s.topicMu.Lock()
	defer s.topicMu.Unlock()
	gone := func(src TopicSource) bool {
		return src.Kind == KindChat && slices.Contains(chats, src.ID) || src.Kind == KindProject && slices.Contains(projects, src.ID)
	}
	strip := func(list []TopicPoint) ([]TopicPoint, bool) {
		changed := false
		var out []TopicPoint
		for _, p := range list {
			kept := slices.DeleteFunc(slices.Clone(p.Sources), gone)
			if len(kept) != len(p.Sources) {
				changed = true
			}
			if len(kept) > 0 {
				p.Sources = kept
				out = append(out, p)
			}
		}
		return out, changed
	}
	var removed []string
	now := time.Now().UTC()
	for _, t := range s.Topics() {
		f, err := s.topicFile(t.Slug)
		if err != nil {
			return removed, err
		}
		var a, b bool
		f.Points, a = strip(f.Points)
		f.Pending, b = strip(f.Pending)
		if !a && !b {
			continue
		}
		if len(f.Points) == 0 && len(f.Pending) == 0 {
			if heldBy(&t.Tagging, groupField) != "" { // a group stays with nothing in it: topics sit under it (topic_organize_group.go)
				if err := s.writeTopic(t, f, now); err != nil {
					return removed, err
				}
				continue
			}
			if unindex != nil {
				if err := unindex(KindTopic, []string{t.Slug}); err != nil {
					return removed, err
				}
			}
			if err := os.RemoveAll(s.path(KindTopic, t.Slug)); err != nil {
				return removed, err
			}
			removed = append(removed, t.Slug)
			continue
		}
		if err := s.writeTopic(t, f, now); err != nil {
			return removed, err
		}
	}
	for _, slug := range projects {
		if err := s.putTopicMark(KindProject, slug, topicMark{}); err != nil {
			return removed, err
		}
	}
	// Pending organizing batches about nothing now (topic_organize_log.go). The topics are gone already: a failure here
	// is logged and leaves the batches waiting, and the forgetting goes on.
	if err := e.topicsRemoved(removed, now); err != nil {
		e.logf("forgetting topics %v: their organizing batches stay as they are: %v", removed, err)
	}
	return removed, nil
}
