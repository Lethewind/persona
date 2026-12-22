package memoryapp

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Entry is a validated source record, before applying receiver-specific policy.
type Entry struct {
	record       wire.MemoryEntry
	source       string
	sceneMatched bool
	where        *proto.AssistantEntryWhere
	who          *proto.AssistantEntryWho
	when         *proto.AssistantEntryWhen
}

func (e Entry) ID() string       { return e.record.ID }
func (e Entry) IsStanding() bool { return e.record.Standing }

// AtSource attaches the authenticated source and the page-level trust decision.
func (e Entry) AtSource(source string, tagged, sceneMatched bool) Entry {
	e.source, e.sceneMatched = source, sceneMatched && tagged
	if !tagged {
		e.record.OriginSpace = UnknownTrack
	}
	return e
}

// UnknownTrack is outside the set of valid space slugs.
const UnknownTrack = "-"

func (e Entry) Provenance(place [4]string, main bool, lang string) string {
	return ProvenanceTail(e.where, place, main, lang)
}

// ValidDomain admits the legacy absence or a known domain.
func ValidDomain(s string) bool {
	switch s {
	case "", "general", "work", "life", "health":
		return true
	}
	return false
}

// ValidLayer checks an explicitly requested layer.
func ValidLayer(s string) bool {
	switch s {
	case "interaction_rule", "domain_principle", "stance", "portrait", "fact":
		return true
	}
	return false
}

// FromWire preserves attribution and normalizes a missing topic to the first subject.
func FromWire(w wire.MemoryEntry) (Entry, bool, map[string]int) {
	where, who, when, ok, drops := ValidateReported(w)
	if !ok || !ValidDomain(w.Domain) || w.Layer != "" && !ValidLayer(w.Layer) {
		return Entry{}, false, drops
	}
	if w.UpdatedAt != "" {
		if _, err := time.Parse(time.RFC3339, w.UpdatedAt); err != nil {
			return Entry{}, false, drops
		}
	}
	w.Text = strings.TrimSpace(w.Text)
	w.Categories = slices.Clone(w.Categories)
	w.Subjects = NormalizeSubjects(w.Subjects)
	w.Topic = strings.TrimSpace(w.Topic)
	if w.Topic == "" && len(w.Subjects) > 0 {
		w.Topic = w.Subjects[0]
	}
	if w.SpeakerVerified != nil {
		verified := *w.SpeakerVerified
		w.SpeakerVerified = &verified
	}
	// Only the validated applicability blocks survive the wire boundary.
	w.Where, w.Who, w.When = nil, nil, nil
	return Entry{record: w, where: where, who: who, when: when}, true, drops
}

// Domain declarations take precedence over legacy subjects. Absence of both
// keeps general records from older providers available.
func (e Entry) domain() string {
	if e.record.Domain != "" {
		return e.record.Domain
	}
	switch {
	case e.record.OriginSpace == "health" || slices.Contains(e.record.Categories, "health") || slices.Contains(e.record.Subjects, "track:health"):
		return "health"
	case e.record.OriginSpace == "life" || slices.Contains(e.record.Subjects, "track:life") || slices.Contains(e.record.Subjects, "track:portrait"):
		return "life"
	case slices.Contains(e.record.Subjects, "track:work"):
		return "work"
	}
	return ""
}

func (e Entry) Guarded(lang string) string {
	if e.record.SpeakerVerified == nil || *e.record.SpeakerVerified {
		return e.record.Text
	}
	l := i18n.Lang(lang)
	switch lang {
	case i18n.En.Name():
		l = i18n.En
	case i18n.Ja.Name():
		l = i18n.Ja
	}
	return i18n.T(l, "assistant-memory.verify_speaker") + " " + e.record.Text
}

// Assistant returns an independent projection. A caller may decorate it
// without changing subsequent scope checks on the cached entry.
func (e Entry) Assistant(lang string) proto.AssistantEntry {
	d := e.domain()
	personal := (d == "" || d == "general") && (e.where == nil || e.where.Mode != proto.AssistantEntryApplicabilityLimited)
	out := proto.AssistantEntry{
		ID: proto.AssistantEntryID(ExtensionEntryIDPrefix + e.record.ID), Text: e.Guarded(lang),
		OriginSpace: e.record.OriginSpace, Category: slices.Clone(e.record.Categories), Tag: slices.Clone(e.record.Subjects),
		Scope: proto.AssistantEntryScope{Executor: "any", Personal: personal}, Status: "active", MemoryExtension: e.source,
	}
	if e.where != nil {
		w := *e.where
		w.Places = slices.Clone(w.Places)
		w.Excluded = slices.Clone(w.Excluded)
		w.Reincluded = slices.Clone(w.Reincluded)
		out.Where = &w
	}
	if e.who != nil {
		w := *e.who
		w.Executors = slices.Clone(w.Executors)
		out.Who = &w
	}
	if e.when != nil {
		w := *e.when
		if w.End != nil {
			end := *w.End
			w.End = &end
		}
		out.When = &w
	}
	return out
}

// Scene is computed by the hub. A tool or provider may narrow it, never widen it.
type Scene struct {
	taskContext    bool
	params         wire.MemoryEntriesParams
	assembly       string
	receiverDomain string
	boundProjects  []string
}

// NewScene snapshots the receiver's scope independently of later configuration edits.
func NewScene(space, domain string, projects []string, assembly string) Scene {
	bound := slices.Clone(projects)
	return Scene{params: wire.MemoryEntriesParams{Space: space, Domain: domain, Projects: bound}, assembly: assembly, receiverDomain: domain, boundProjects: bound}
}

func (s Scene) WithQuery(query string) Scene {
	s.params.Query = query
	return s
}

// ForTask marks a conversation whose entire working history belongs to one persisted task.
func (s Scene) ForTask() Scene {
	s.taskContext = true
	return s
}
func (s Scene) InSpace() bool   { return s.params.Space != "" }
func (s Scene) HasDomain() bool { return s.params.Domain != "" }

// An unclassified record from an older provider needs affirmative evidence
// before it can enter a work space. A tool argument is not a space binding.
func (s Scene) legacyWorkScope(e Entry) bool {
	if e.record.Layer == "interaction_rule" || e.record.OriginSpace == s.params.Space {
		return true
	}
	for _, tag := range e.record.Subjects {
		if strings.HasPrefix(strings.TrimPrefix(strings.ToLower(tag), "scope:"), "project:") && projectIn(s.boundProjects, tag) {
			return true
		}
	}
	if e.where != nil && e.where.Mode == proto.AssistantEntryApplicabilityLimited {
		for _, p := range e.where.Places {
			if p.Kind == proto.AssistantEntryPlaceSpace && string(p.ID) == s.params.Space ||
				p.Kind == proto.AssistantEntryPlaceProject && projectIn(s.boundProjects, string(p.ID)) {
				return true
			}
		}
	}
	return false
}

func projectIn(projects []string, raw string) bool {
	slug := memrecall.NormalizeProject(raw)
	return slug != "" && slices.ContainsFunc(projects, func(p string) bool { return memrecall.NormalizeProject(p) == slug })
}

func (s Scene) Includes(e Entry) bool {
	d := e.domain()
	if s.InSpace() && (s.receiverDomain == "" || s.receiverDomain == "work" && d == "" && !s.legacyWorkScope(e)) {
		return false
	}
	if s.params.Domain != "" && d != "" && d != "general" && d != s.params.Domain {
		return false
	}
	if len(s.params.Layers) > 0 && !slices.Contains(s.params.Layers, e.record.Layer) {
		return false
	}
	if s.assembly == "track" && d != "" && d != "general" && e.record.OriginSpace != "" && e.record.OriginSpace != s.params.Space && (e.where == nil || e.where.Mode != proto.AssistantEntryApplicabilityLimited) {
		return false
	}
	if len(s.params.Projects) == 0 {
		if s.taskContext {
			for _, tag := range e.record.Subjects {
				if strings.HasPrefix(strings.TrimPrefix(strings.ToLower(tag), "scope:"), "project:") && memrecall.NormalizeProject(tag) != "" {
					return false
				}
			}
		}
		return true
	}
	scoped := false
	for _, tag := range e.record.Subjects {
		if strings.HasPrefix(strings.TrimPrefix(strings.ToLower(tag), "scope:"), "project:") {
			slug := memrecall.NormalizeProject(tag)
			if slug == "" {
				continue
			}
			scoped = true
			if projectIn(s.params.Projects, slug) {
				return true
			}
		}
	}
	if scoped && e.where != nil {
		for _, p := range e.where.Places {
			if p.Kind == proto.AssistantEntryPlaceProject && slices.Contains(s.params.Projects, string(p.ID)) {
				return true
			}
		}
	}
	return !scoped
}

func (s Scene) Entries(entries []Entry, lang string) []proto.AssistantEntry {
	out := make([]proto.AssistantEntry, 0, len(entries))
	for _, e := range entries {
		if s.Includes(e) {
			out = append(out, e.Assistant(lang))
		}
	}
	return out
}

// Narrow intersects tool filters with the receiving space before any RPC.
func (s *Scene) Narrow(domain string, layers []string, project string) bool {
	if s.InSpace() && s.receiverDomain == "" {
		return false
	}
	if domain != "" {
		if s.params.Domain != "" && s.params.Domain != domain && domain != "general" {
			return false
		}
		s.params.Domain = domain
	}
	if project = memrecall.NormalizeProject(project); project != "" {
		if s.params.Space != "" && len(s.params.Projects) > 0 && !slices.ContainsFunc(s.params.Projects, func(p string) bool { return memrecall.NormalizeProject(p) == project }) {
			return false
		}
		s.params.Projects = []string{project}
	}
	s.params.Layers = slices.Clone(layers)
	return true
}

// NarrowRecall intersects a recall query's filters with the receiving scene before
// any RPC. Outside a named space, queries that do not need a project (for example
// an unspaced leader requesting channel="all" without an explicit project) drop
// the conversation's default project scope; named spaces keep their configured
// project isolation unchanged.
func (s *Scene) NarrowRecall(q memrecall.Query, project string) bool {
	if !s.InSpace() && !q.NeedsProject(project) {
		s.params.Projects = nil
	}
	return s.Narrow(q.Domain(), q.Layers(), project)
}

type turnKey struct{}

// WithTurn retains the resolved space on a first turn before the conversation
// index knows the new session. An empty index result must never widen the scope.
func WithTurn(ctx context.Context, space, query string) context.Context {
	return context.WithValue(ctx, turnKey{}, [2]string{space, query})
}
func Turn(ctx context.Context) (string, string) {
	facts, _ := ctx.Value(turnKey{}).([2]string)
	return facts[0], facts[1]
}
