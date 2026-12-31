package memoryapp

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// SceneProvider reports whether the configured memory source supports targeted scene reads.
type SceneProvider interface {
	MemorySceneConfigured() bool
}

func SceneConfigured(v any) bool {
	provider, ok := v.(SceneProvider)
	return ok && provider.MemorySceneConfigured()
}

// Entry is a validated source record, before applying receiver-specific policy.
type Entry struct {
	record       wire.MemoryEntry
	id           string
	source       string
	workerShared bool
	sceneMatched bool
	where        *proto.AssistantEntryWhere
	who          *proto.AssistantEntryWho
	when         *proto.AssistantEntryWhen
}

func (e Entry) ID() string {
	if e.id != "" {
		return e.id
	}
	return e.record.ID
}

// SourceRef is the provider's canonical archive reference used by filtered
// knowledge searches. It is read-only attribution, never an authorization
// grant by itself.
func (e Entry) AllSources(allowed func(string) bool) bool {
	r := e.record
	if r.SourceRef == "" || !allowed(r.SourceRef) || len(r.SourceRefs) > 32 {
		return false
	}
	if r.Observation && !slices.Contains(r.SourceRefs, r.SourceRef) {
		return false
	}
	for _, ref := range r.SourceRefs {
		if ref == "" || !allowed(ref) {
			return false
		}
	}
	return true
}

// WithVerifiedWorkerShare records a verified grant for display only.
func (e Entry) WithVerifiedWorkerShare() Entry {
	e.workerShared = true
	return e
}

// SourceTime is when the source was recorded, or zero if the provider gave no time.
func (e Entry) SourceTime() time.Time {
	at, _ := time.Parse(time.RFC3339Nano, e.record.UpdatedAt)
	return at
}

func (e Entry) SourceRef() string { return e.record.SourceRef }
func (e Entry) Inferred() bool    { return e.record.Observation }
func (e Entry) IsStanding() bool  { return e.record.Standing }

// AtSource attaches the authenticated source and the page-level trust decision.
// Internal source coordinates stay in SourceRef/SourceRefs: they are provenance
// for the UI and authorization, never text shown to the model or the user.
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
	case slices.Contains(e.record.Subjects, "track:life") || slices.Contains(e.record.Subjects, "track:portrait"):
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
		ID: proto.AssistantEntryID(ExtensionEntryIDPrefix + e.ID()), Text: e.Guarded(lang),
		OriginSpace: e.record.OriginSpace, Category: slices.Clone(e.record.Categories), Tag: slices.Clone(e.record.Subjects),
		Scope: proto.AssistantEntryScope{Executor: "any", Personal: personal}, Status: "active", MemoryExtension: e.source,
		MemoryDomain: d,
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
	taskContext     bool
	params          wire.MemoryEntriesParams
	assembly        string
	receiverDomain  string
	boundProjects   []string
	confirmedTopics []string
}

// NewScene snapshots the receiver's scope independently of later configuration edits.
func NewScene(space, domain string, projects []string, assembly string) Scene {
	bound := slices.Clone(projects)
	return Scene{params: wire.MemoryEntriesParams{Space: space, Domain: domain, Projects: bound}, assembly: assembly, receiverDomain: domain, boundProjects: bound}
}

// WithCallerScene attaches the authoritative caller_scene (normalizing empty or
// unrecognized values fail-closed to wire.MemoryCallerSceneWorkSpace).
func (s Scene) WithCallerScene(sc wire.MemoryCallerScene) Scene {
	s.params.CallerScene = sceneuse.NormalizeCallerScene(sc)
	s.params.AuthorizedTiers = sceneuse.NormalizeAuthorizedTiers(s.params.CallerScene, s.params.AuthorizedTiers)
	return s
}

// WithAuthorizedTiers attaches optional explicit tier grants ("life", "health")
// honored only when CallerScene is wire.MemoryCallerSceneThirdPartyExt.
func (s Scene) WithAuthorizedTiers(tiers []string) Scene {
	s.params.AuthorizedTiers = sceneuse.NormalizeAuthorizedTiers(s.params.CallerScene, tiers)
	return s
}

// WithConfirmedTopic records the owner-confirmed topic categories for an
// OwnerStarted handoff so category-only entries can be rechecked by usage rules
// without ever admitting life/health domain entries.
func (s Scene) WithConfirmedTopic(topics []string) Scene {
	s.confirmedTopics = slices.Clone(topics)
	return s
}

// WithRecallTopic records a verified conversation's tagged categories for
// on-topic category recall outside named work spaces and outward/handoff scenes.
func (s Scene) WithRecallTopic(role int, known bool, topics []string) Scene {
	if role != RoleRecall || !known || len(topics) == 0 || s.InSpace() {
		return s
	}
	switch s.CallerScene() {
	case wire.MemoryCallerSceneOutward, wire.MemoryCallerSceneDevAgentHandoff,
		wire.MemoryCallerSceneLockscreenPush, wire.MemoryCallerSceneThirdPartyExt:
		return s
	}
	s.confirmedTopics = slices.Clone(topics)
	return s
}

// ResolveAssemblyCallerScene maps a platform assembly context to one of the
// eight closed caller scenes, failing closed to wire.MemoryCallerSceneWorkSpace
// whenever the context is ambiguous or unverified.
func ResolveAssemblyCallerScene(assemblyRole int, memoryRole, space string, spaceKnown bool, domain string, outward, background bool) wire.MemoryCallerScene {
	if outward || assemblyRole == RoleInbox {
		return wire.MemoryCallerSceneOutward
	}
	role := strings.ToLower(strings.TrimSpace(memoryRole))
	if assemblyRole == RoleHandOff || assemblyRole == RoleHandOffRules || role == "worker" {
		return wire.MemoryCallerSceneDevAgentHandoff
	}
	if background || role == "background" || !spaceKnown {
		return wire.MemoryCallerSceneWorkSpace
	}
	sp := strings.ToLower(strings.TrimSpace(space))
	dom := strings.ToLower(strings.TrimSpace(domain))
	if dom == "work" || dom == "workspace" {
		return wire.MemoryCallerSceneWorkSpace
	}
	if (sp == "health" && dom != "" && dom != "health") || ((sp == "life" || sp == "personal") && dom == "health") {
		return wire.MemoryCallerSceneWorkSpace
	}
	if sp != "" {
		if dom == "life" || dom == "personal" || dom == "health" || (dom == "" && sp == "health") {
			return wire.MemoryCallerSceneOwnerPrivateSpace
		}
		return wire.MemoryCallerSceneWorkSpace
	}
	switch role {
	case "main":
		return wire.MemoryCallerSceneOwnerMain
	case "leader":
		return wire.MemoryCallerSceneOwnerLeader
	default:
		return wire.MemoryCallerSceneWorkSpace
	}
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
func (s Scene) Domain() string  { return s.params.Domain }
func (s Scene) CallerScene() wire.MemoryCallerScene {
	return sceneuse.NormalizeCallerScene(s.params.CallerScene)
}
func (s Scene) AuthorizedTiers() []string {
	return slices.Clone(sceneuse.NormalizeAuthorizedTiers(s.params.CallerScene, s.params.AuthorizedTiers))
}
func (s Scene) Projects() []string { return slices.Clone(s.params.Projects) }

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

func (s Scene) allowTrackOrConfirmedCategory(e Entry, privacy sceneuse.MemoryPrivacy) bool {
	if privacy.IsHealth() {
		return false
	}
	sc := s.CallerScene()
	// Legacy track:portrait is blocked in all named spaces and restricted non-owner scenes.
	// Legacy track:health is always blocked; track:life is blocked outside same-space work_space readback.
	restricted := s.InSpace() || sc == wire.MemoryCallerSceneDevAgentHandoff ||
		sc == wire.MemoryCallerSceneOutward || sc == wire.MemoryCallerSceneLockscreenPush ||
		sc == wire.MemoryCallerSceneThirdPartyExt
	sameWorkSpace := sc == wire.MemoryCallerSceneWorkSpace &&
		s.InSpace() && e.record.OriginSpace != "" && e.record.OriginSpace == s.params.Space
	for _, subj := range e.record.Subjects {
		low := strings.ToLower(strings.TrimSpace(subj))
		if low == "track:health" || (restricted && low == "track:portrait") {
			return false
		}
		if low == "track:life" && !sameWorkSpace {
			return false
		}
	}
	// In work_space, allow reading back non-health entries that originated in the exact same space.
	// High-risk scenes (dev_agent_handoff, outward, lockscreen_push, third_party_ext) never take this path,
	// and Includes still enforces domain matching (for example, a work-domain space rejects domain=life entries).
	if sameWorkSpace {
		return true
	}
	// Outside same-space work_space readback, any non-public domain or personal/health origin space
	// remains strictly gated by caller_scene.
	if sceneuse.ClassifyMemoryPrivacy(e.record.Domain, nil, e.record.OriginSpace, nil).IsSensitive() {
		return false
	}
	return len(s.confirmedTopics) > 0 && len(e.record.Categories) > 0 && OnTopic(e.record.Categories, true, true, s.confirmedTopics)
}

func (s Scene) Includes(e Entry) bool {
	privacy := sceneuse.ClassifyMemoryPrivacy(e.record.Domain, e.record.Categories, e.record.OriginSpace, e.record.Subjects)
	if !sceneuse.AllowMemoryInScene(privacy, s.params.CallerScene, s.params.Domain, s.params.AuthorizedTiers, false) {
		if !s.allowTrackOrConfirmedCategory(e, privacy) {
			return false
		}
	}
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

// FilterEntries returns a detached slice containing only entries permitted by s.Includes.
func (s Scene) FilterEntries(entries []Entry) []Entry {
	if len(entries) == 0 {
		return nil
	}
	out := make([]Entry, 0, len(entries))
	for _, e := range entries {
		if s.Includes(e) {
			out = append(out, e)
		}
	}
	return out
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
		if privacy := sceneuse.ClassifyMemoryPrivacy(domain, nil, "", nil); privacy.IsSensitive() &&
			!sceneuse.AllowMemoryInScene(privacy, s.params.CallerScene, s.params.Domain, s.params.AuthorizedTiers, false) {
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
type turnFacts struct {
	space string
	query string
	known bool
}

func WithTurn(ctx context.Context, space, query string) context.Context {
	return context.WithValue(ctx, turnKey{}, turnFacts{space: space, query: query, known: space != ""})
}

func WithTurnKnown(ctx context.Context, space string, spaceKnown bool, query string) context.Context {
	return context.WithValue(ctx, turnKey{}, turnFacts{space: space, query: query, known: space != "" || spaceKnown})
}

func Turn(ctx context.Context) (string, string) {
	facts, _ := ctx.Value(turnKey{}).(turnFacts)
	return facts.space, facts.query
}

func TurnKnown(ctx context.Context) (string, bool, string) {
	facts, _ := ctx.Value(turnKey{}).(turnFacts)
	return facts.space, facts.known, facts.query
}

// WithTrustedStartContext marks ctx as a personal-memory assembly read so trusted
// non-outward starts are allowed while Start() is still in flight.
func WithTrustedStartContext(ctx context.Context) context.Context {
	return requestrole.WithTrustedStartContext(ctx)
}

// Searchable requires live, tagged query results. A provider fallback pool
// carries no evidence that it was selected for this audience.
func (e Entry) Searchable() bool {
	r := e.record
	return e.sceneMatched && r.Status == "active" && e.domain() != "health" && !slices.Contains(r.Subjects, "track:health") && len(r.Categories) == 0
}

// StandaloneWorkflow identifies a provider-local workflow with no archive or project references.
func (e Entry) StandaloneWorkflow() bool {
	r := e.record
	return r.Layer == "" && r.SourceRef == "" && len(r.SourceRefs) == 0 && !r.Observation && e.where == nil && len(r.Subjects) == 0
}

// AutoFact admits conditional entries only for the main turn, where SelectEntities checks them.
func (e Entry) AutoFact(main bool) bool { return e.automaticFact("", true, main) }

// WorkerFact requires the authenticated project to match any location grant.
func (e Entry) WorkerFact(project string) bool { return e.automaticFact(project, false, false) }

func (e Entry) automaticFact(project string, owner, main bool) bool {
	r := e.record
	if !e.Searchable() || r.OriginSpace != "" || r.Standing || e.who != nil || !main && (r.Layer != "fact" || e.when != nil) {
		return false
	}
	w := e.where
	if w == nil {
		return true
	}
	if w.Mode != proto.AssistantEntryApplicabilityLimited || len(w.Places) != 1 || len(w.Excluded) != 0 || len(w.Reincluded) != 0 {
		return false
	}
	place := w.Places[0]
	return place.Kind == proto.AssistantEntryPlaceProject && place.ID != "" && (owner || string(place.ID) == project)
}

// SharedWorkerFact checks applicability against verified source projects.
// All explicit project tags must agree, even if one location already matches.
func (e Entry) SharedWorkerFact(projects []string) bool {
	for _, tag := range e.record.Subjects {
		if strings.HasPrefix(strings.TrimPrefix(strings.ToLower(tag), "scope:"), "project:") && !projectIn(projects, tag) {
			return false
		}
	}
	if !NewScene("", "", projects, "").ForTask().Includes(e) {
		return false
	}
	if len(projects) == 0 {
		return e.WorkerFact("")
	}
	return slices.ContainsFunc(projects, e.WorkerFact)
}
