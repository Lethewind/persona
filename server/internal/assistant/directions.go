package assistant

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistant/swarmboard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// Directions (docs/design/proposals/owner-at-a-glance.md "Stored", #3484): one record per leader conversation, kept in
// the assistant's store as assistant.directions (like assistant.titles), listed by GET /api/v1/assistant/leaders and
// carried on the snapshot's session views (SessionView.Direction; not yet on the apps' session rows: every field there
// costs each list copy, W1 decides).
// Who is a leader is still only assistant.leaders, and which task is whose still supervision.supervisor: a record only
// says which project the direction is filed under, who filed it, since when, and when it ended.
//
// The extensions granted leaders.read are told of each leader once per change (leader.changed): made, retitled, filed
// under another project, ended (it left assistant.leaders; nothing is deleted) or made a leader again. What they were
// last told is kept with the record, so a restart or a replay of the same state tells nothing again.

const directionsKey = settings.DirectionsKey

// Who filed a direction.
const (
	directionByAssistant = "assistant" // the hub, from the leader's own tasks or (H3) its routing
	directionByUser      = "user"      // the owner's choice: never redone by the hub
)

// directionsSettle is how long a change waits for the rest before the leaders are compared again.
const directionsSettle = time.Second

// directionOutside identifies a direction without a Persona conversation and, when both ids are present, the outside
// coding Agent it stands for. It is persisted in assistant_outside_directions, not in the legacy JSON direction record.
type directionOutside struct {
	MachineID string `json:"machine_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

// direction is one leader's record. Told is what the extensions were last told of it (nil: nothing yet).
type direction struct {
	MachineID string            `json:"machine_id,omitempty"`
	Outside   *directionOutside `json:"-"`
	Project   string            `json:"project,omitempty"`
	By        string            `json:"by"`
	At        time.Time         `json:"at"`
	EndedAt   *time.Time        `json:"ended_at,omitempty"`
	Told      *leaderTold       `json:"told,omitempty"`
	// Name: the name the owner or the secretary gave the direction (#3679, "" none: directionName falls back); NameBy
	// who gave it (directionByUser or directionByAssistant).
	Name   string `json:"name,omitempty"`
	NameBy string `json:"name_by,omitempty"`
	// Progress: the leader's latest own summary (leader_progress, #3679).
	Progress *leaderProgress `json:"progress,omitempty"`
	// Notes: what the owner wrote for this direction (#10086, direction_notes.go), "" none; NotesAt when, at
	// millisecond precision (older records: finer). NotesLastAt: the last NotesAt issued, kept when the notes are
	// cleared, so a later save never issues it again (nil on older records: NotesAt is).
	Notes       string     `json:"notes,omitempty"`
	NotesAt     *time.Time `json:"notes_at,omitempty"`
	NotesLastAt *time.Time `json:"notes_last_at,omitempty"`
	// NotesInEffect: the notes block the conversation was last given (notesInEffect, #11392): set by a send that found
	// it idle (its leader's block, or "" once it is no leader) and, before any did, by the first notes save while it
	// leads (the block of the notes before that save); nil while unknown. RoleInEffect is the role policy sent with it.
	// A direction ended or made again keeps both until an idle send, so a working process never gets a new fingerprint.
	NotesInEffect    *string                        `json:"notes_in_effect,omitempty"`
	RoleInEffect     string                         `json:"role_in_effect,omitempty"`
	AutoReviewPolicy assistantwire.AutoReviewPolicy `json:"auto_review_policy,omitempty"`
}

type leaderTold struct {
	Title   string `json:"title"`
	Name    string `json:"name,omitempty"`
	Project string `json:"project,omitempty"`
	Ended   bool   `json:"ended,omitempty"`
}

func directionName(d *direction, title, projectName string) string {
	explicit := ""
	if d != nil {
		explicit = d.Name
	}
	return convpins.DirectionName(explicit, title, projectName)
}

// projectNames are the knowledge base's names of the projects slugs name, by slug (one missing from the knowledge base
// has none); false when it could not be read. Callers name the few projects they show, the directions' own
// (directionProjects): each is one meta.json, where listing every project read thousands of them every few seconds
// (#21958).
func (s *Service) projectNames(ctx context.Context, slugs ...string) (map[string]string, bool) {
	e, err := s.knowledge.Get(ctx)
	if err != nil || e == nil {
		return nil, false
	}
	out := make(map[string]string, len(slugs))
	for _, slug := range slugs {
		if _, done := out[slug]; done {
			continue
		}
		if p, ok := kbProjectBySlug(e, slug); ok {
			out[slug] = p.Name
		}
	}
	return out, true
}

// kbProjectBySlug is the knowledge base's project slug, read from its own meta.json (not found among every project's).
func kbProjectBySlug(e *kb.Engine, slug string) (*kb.Project, bool) {
	if slug == "" {
		return nil, false
	}
	p, ok := e.Store.Project(slug)
	if !ok || p.Slug != slug {
		return nil, false
	}
	return p, true
}

// directionProjects are the projects the directions are filed under, then more: the slugs projectNames is asked for
// to name every direction.
func (s *Service) directionProjects(ctx context.Context, more ...string) []string {
	b := &s.directions
	b.mu.Lock()
	defer b.mu.Unlock()
	out := slices.Clone(more)
	if !s.directionsLocked(ctx) {
		return out
	}
	for _, d := range b.m {
		if d.Project != "" {
			out = append(out, d.Project)
		}
	}
	return out
}

// nameOf is direction d's name with the project names pn (ok false: unreadable; then a project's name last told
// stands, rather than telling the extensions another name only for want of the knowledge base).
func nameOf(d *direction, title string, pn map[string]string, ok bool) string {
	if d != nil && d.Name == "" && d.Project != "" && !ok && d.Told != nil && d.Told.Name != "" {
		return d.Told.Name
	}
	return directionName(d, title, pn[d.Project])
}

type directionBook struct {
	seats      supervisionstore.Cache
	mu         sync.Mutex
	loaded     bool
	m          map[string]*direction // by leader conversation id
	todoLabels map[string]string     // last labels observed by directionsSync, including fallbacks
	armed      bool                  // a compare is scheduled
	timer      *time.Timer           // its real-clock timer while armed
	runs       sync.WaitGroup        // real-clock callbacks scheduled or running; directionsStop waits for them
	after      func(d time.Duration, f func())
	now        func() time.Time // tests: the clock notes are saved and the owner's messages are aged by (nil: time.Now)
	// inflight: by conversation, the moves of its notes block in effect and the owner's messages whose outcomes are
	// not yet known (direction_notes.go notesSendOutcome); ownerSeen: the owner's latest message ids it gave parameters
	// for (notesOwnerCarry); namedOn: one more than the newest connection to the hub on which a notice named its
	// message (hubConnOf; 0 none), so its notices name their messages (notesOwnerOutcome). In memory only.
	inflight  map[string]*notesFlight
	ownerSeen map[string][]string
	namedOn   uint64
	handoffs  convpins.DirectionHandoff
}

// clock is now on b's clock; b.mu is held.
func (b *directionBook) clock() time.Time {
	if b.now != nil {
		return b.now()
	}
	return time.Now()
}

// outsideDirectionStore is the manager database's conversationless-direction persistence. It is separate from Store's
// base settings contract so lightweight assistant stores keep their existing behavior; outside creation requires it.
type outsideDirectionStore interface {
	OutsideDirections(context.Context) (map[string]db.OutsideDirection, error)
	CreateOutsideDirection(context.Context, string, db.OutsideDirection, map[string]any) error
}

// directionsLocked reads the book once; b.mu is held. A failed read leaves it unloaded: nothing is told or saved over it.
func (s *Service) directionsLocked(ctx context.Context) bool {
	b := &s.directions
	if b.loaded {
		return true
	}
	m := map[string]*direction{}
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, directionsKey, &m); err != nil {
			s.logf("load assistant directions: %v", err)
			return false
		}
	}
	if m == nil {
		m = map[string]*direction{}
	}
	if st, ok := s.store().(outsideDirectionStore); ok {
		outside, err := st.OutsideDirections(ctx)
		if err != nil {
			s.logf("load outside directions: %v", err)
			return false
		}
		for id, ref := range outside {
			if d := m[id]; d != nil {
				d.Outside = &directionOutside{MachineID: ref.MachineID, SessionID: ref.SessionID}
			}
		}
	}
	b.m, b.loaded = m, true
	return true
}

func (s *Service) saveDirectionsLocked(ctx context.Context) {
	if err := s.saveDirectionsCheckedLocked(ctx); err != nil {
		s.logf("save assistant directions: %v", err)
	}
}

// saveDirectionsCheckedLocked durably saves the book, returning a failure an authoritative writer must not hide.
func (s *Service) saveDirectionsCheckedLocked(ctx context.Context) error {
	st := s.store()
	if st == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	defer s.directions.seats.Invalidate()
	return st.PutSetting(ctx, directionsKey, s.directions.m)
}

// directionsSoon schedules comparing the leaders with what the extensions were told, once the changes of the next
// directionsSettle are in. It is called whenever the snapshot is published (titles, settings and todos all publish),
// so no writer of a leader, a title or a project has to remember it.
func (s *Service) directionsSoon() {
	b := &s.directions
	f := func() {
		s.directionsSync(context.Background())
		s.leaderReportsSync(context.Background(), time.Now(), false) // a review just written (leader_reports.go)
	}
	b.mu.Lock()
	if b.armed {
		b.mu.Unlock()
		return
	}
	b.armed = true
	after := b.after
	if after != nil {
		b.mu.Unlock()
		after(directionsSettle, f)
		return
	}
	b.runs.Add(1)
	b.timer = time.AfterFunc(directionsSettle, func() {
		defer b.runs.Done()
		b.mu.Lock()
		b.timer = nil
		b.mu.Unlock()
		f()
	})
	b.mu.Unlock()
}

// directionsStop stops the pending directions timer and waits for a callback already running: Close and the end of Run
// call it so no compare or leader report logs into a test after the service closed.
func (s *Service) directionsStop() {
	b := &s.directions
	b.mu.Lock()
	if b.timer != nil && b.timer.Stop() {
		b.runs.Done()
		b.armed = false
	}
	b.timer = nil
	b.mu.Unlock()
	b.runs.Wait()
}

// directionMachineNow is the computer hosting conversation id, by the settings as they are (directionMachine).
func (s *Service) directionMachineNow(ctx context.Context, id string) string {
	return s.directionMachine(ctx, s.settings(ctx), id)
}

// directionMachine is the authoritative computer hosting conversation id: the main conversation's
// routed machine, the background supervisor's machine, the persisted direction record's machine for a
// conversation-backed direction, else the computer listing id as an assistant conversation, else cfg.MachineID.
func (s *Service) directionMachine(ctx context.Context, cfg Settings, id string) string {
	m, _, _ := s.lookupConversationMachine(ctx, cfg, id, 1)
	return m
}

// activeLeaderMachines returns distinct computers hosting active conversation-backed direction leaders
// (excluding outside directions and the main conversation).
func (s *Service) activeLeaderMachines(ctx context.Context, cfg Settings) []string {
	var out []string
	seen := map[string]bool{}
	for _, id := range cfg.Leaders {
		if id == "" || id == cfg.Main {
			continue
		}
		if d := s.directionOf(id); d != nil && d.Outside != nil {
			continue
		}
		m := s.directionMachine(ctx, cfg, id)
		if m == "" {
			continue
		}
		canon := s.canonical(m)
		if seen[canon] {
			continue
		}
		seen[canon] = true
		out = append(out, m)
	}
	return out
}

// assistantMachines returns distinct computers owned by this manager that may host assistant conversations,
// always starting with cfg.MachineID when configured.
func (s *Service) assistantMachines(ctx context.Context, cfg Settings) []string {
	var out []string
	seen := map[string]bool{}
	add := func(m string) {
		if m == "" {
			return
		}
		canon := s.canonical(m)
		if seen[canon] {
			return
		}
		seen[canon] = true
		out = append(out, m)
	}
	add(cfg.MachineID)
	add(cfg.MainMachineID)
	for _, lm := range s.activeLeaderMachines(ctx, cfg) {
		add(lm)
	}
	if s.devs != nil {
		for _, m := range s.strictFleetMachines() {
			add(m.ID)
		}
	} else {
		for _, d := range s.devices(ctx) {
			add(d.ID)
		}
	}
	return out
}

// directionsSync brings the records up to assistant.leaders and tells the extensions what changed: a leader without a
// record gets one; one that left the list is ended; one made a leader again is no longer ended. Each leader's title and
// project are compared with what was last told; a difference is told once and remembered.
func (s *Service) directionsSync(ctx context.Context) {
	b := &s.directions
	b.mu.Lock()
	if b.timer != nil && b.timer.Stop() {
		b.runs.Done()
	}
	b.timer = nil
	b.armed = false
	b.mu.Unlock()
	if !s.todosLoaded() {
		return // the projects come from the todos: the next publish after they load compares again
	}
	if err := s.repairDirectionLeaders(ctx); err != nil {
		s.logf("reconcile direction leaders: %v", err)
		return
	}
	cfg := s.settings(ctx)
	titles, ok := s.conversationTitles()
	if !ok {
		return
	}
	projects := s.leaderProjects()
	pnames, pok := s.projectNames(ctx, s.directionProjects(ctx, slices.Collect(maps.Values(projects))...)...)
	now := time.Now().UTC()
	tell := s.todoEventsOn()
	var deleted map[string]deletedConversation
	if len(cfg.Leaders) != 0 {
		var err error
		if deleted, err = s.deletedConversationsSnapshot(ctx); err != nil {
			return
		}
	}
	leaderMachines := make(map[string]string, len(cfg.Leaders))
	for _, id := range cfg.Leaders {
		if id == "" || id == cfg.Main {
			continue
		}
		host := s.directionMachine(ctx, cfg, id)
		// Routing may fall back to the manager. Never record a deleted location as this
		// direction's host: a later reconciliation would mistake that guess for deletion proof.
		if len(deleted) != 0 && slices.ContainsFunc(s.physicalAliases(host), func(alias string) bool {
			row, ok := lookupRuntimeListID(deleted, alias, id)
			return ok && !row.Hidden
		}) {
			continue
		}
		leaderMachines[id] = host
	}

	b.mu.Lock()
	if !s.directionsLocked(ctx) {
		b.mu.Unlock()
		return
	}
	changed := false
	var notices []assistantwire.LeaderChangedEvent
	leaders := map[string]bool{}
	for _, id := range cfg.Leaders {
		if id == "" || id == cfg.Main {
			continue
		}
		leaders[id] = true
		d := b.m[id]
		if d == nil {
			d = &direction{MachineID: leaderMachines[id], By: directionByAssistant, At: now}
			b.m[id], changed = d, true
		} else if d.Outside == nil && d.MachineID == "" {
			if m := leaderMachines[id]; m != "" {
				d.MachineID, changed = m, true
			}
		}
		if d.EndedAt != nil {
			d.EndedAt, changed = nil, true
		}
		if d.Project == "" && d.By == directionByAssistant && projects[id] != "" { // never one the owner filed
			d.Project, changed = projects[id], true
		}
	}
	ids := make([]string, 0, len(b.m))
	for id := range b.m {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	labels := make(map[string]string, len(ids))
	for _, id := range ids {
		d := b.m[id]
		if !leaders[id] && d.EndedAt == nil {
			d.EndedAt, changed = &now, true
		}
		curName := nameOf(d, titles[id].title, pnames, pok)
		if id != "" && id != cfg.Main {
			labels[id] = curName
		}
		curTitle := titles[id].title
		if d.Outside != nil {
			curTitle = curName // no conversation title exists; event consumers still get a useful non-empty title
		}
		cur := leaderTold{Title: curTitle, Name: curName, Project: d.Project, Ended: d.EndedAt != nil}
		if d.Told != nil && *d.Told == cur || !tell {
			continue
		}
		if d.Told == nil && cur.Ended {
			d.Told, changed = &cur, true // ended before anyone was told of it: nothing to end
			continue
		}
		d.Told, changed = &cur, true
		notices = append(notices, assistantwire.LeaderChangedEvent{ID: id, Title: cur.Title, Name: cur.Name, Project: cur.Project, Ended: cur.Ended})
	}
	if changed {
		s.saveDirectionsLocked(ctx) // before telling: a crash between the two loses an event rather than repeating one
	}
	for _, n := range notices {
		s.todoQueue(todoNotice{assistantwire.EventLeaderChanged, n})
	}
	labelsChanged := !maps.Equal(b.todoLabels, labels)
	b.todoLabels = labels
	b.mu.Unlock()
	if changed || labelsChanged {
		s.directionTreeSoon()
	}
	if labelsChanged {
		s.todoRevisionChanged()
	}
	if changed {
		go s.publish(context.WithoutCancel(ctx)) // the snapshot carries the records (SessionView.Direction)
	}
}

// leaderProjects is, for each conversation that supervises tasks, the knowledge-base project most of its tasks are
// filed under (ties: the most recent task's); "" when none is. A direction the hub files itself starts there.
func (s *Service) leaderProjects() map[string]string {
	type tally struct {
		n    int
		last time.Time
	}
	counts := map[string]map[string]*tally{}
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t.Supervision == nil || t.Supervision.Supervisor == "" || t.Project == "" {
			continue
		}
		by := counts[t.Supervision.Supervisor]
		if by == nil {
			by = map[string]*tally{}
			counts[t.Supervision.Supervisor] = by
		}
		c := by[t.Project]
		if c == nil {
			c = &tally{}
			by[t.Project] = c
		}
		c.n++
		if t.CreatedAt.After(c.last) {
			c.last = t.CreatedAt
		}
	}
	s.todos.mu.RUnlock()
	out := map[string]string{}
	for lead, by := range counts {
		best, bestTally := "", tally{}
		for p, c := range by {
			if c.n > bestTally.n || c.n == bestTally.n && (c.last.After(bestTally.last) || c.last.Equal(bestTally.last) && p < best) {
				best, bestTally = p, *c
			}
		}
		out[lead] = best
	}
	return out
}

// directionViews are the records as the session lists carry them, by leader conversation id (ended ones too: their
// conversation stays, and says it was a direction); false while they could not be read.
func (s *Service) directionViews(ctx context.Context) (map[string]*proto.Direction, bool) {
	b := &s.directions
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.directionsLocked(ctx) {
		return nil, false
	}
	out := make(map[string]*proto.Direction, len(b.m))
	for id, d := range b.m {
		if d.Outside != nil {
			continue // a direction id is not proof that a Persona conversation exists
		}
		out[id] = &proto.Direction{Project: d.Project, By: d.By, At: d.At, EndedAt: d.EndedAt}
	}
	return out, true
}

// leaderView is a leader as GET /api/v1/assistant/leaders lists it: what leader.changed says of it, and its record.
type leaderView struct {
	assistantwire.LeaderChangedEvent
	// External marks a direction with no Persona conversation. MachineID and SessionID together name its optional
	// outside Agent; both are empty for a standalone direction. The direction ID is never that Agent's session ID.
	External  bool   `json:"external,omitempty"`
	MachineID string `json:"machine_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	// Progress: the leader's latest own summary (leader_progress), nil before its first.
	Progress *leaderProgress `json:"progress,omitempty"`
	// Notes: what the owner wrote for the direction (direction_notes.go), NotesAt when (null with no notes: the
	// value a save sends back as notes_at, #11392); the leader and the direction's new Agents are given them.
	Notes            string                         `json:"notes,omitempty"`
	NotesAt          *time.Time                     `json:"notes_at"`
	AutoReviewPolicy assistantwire.AutoReviewPolicy `json:"auto_review_policy,omitempty"`
	By               string                         `json:"by"`
	At               time.Time                      `json:"at"`
	EndedAt          *time.Time                     `json:"ended_at,omitempty"`
}

// directionLeaderView is one direction's read model, shared by creation, progress writes and GET leaders.
func directionLeaderView(id string, d *direction, title string, pnames map[string]string, pok bool) leaderView {
	name := nameOf(d, title, pnames, pok)
	if d.Outside != nil {
		title = name
	}
	v := leaderView{LeaderChangedEvent: assistantwire.LeaderChangedEvent{ID: id, Title: title, Name: name,
		Project: d.Project, Ended: d.EndedAt != nil}, Progress: d.Progress, Notes: d.Notes, NotesAt: d.NotesAt,
		AutoReviewPolicy: d.AutoReviewPolicy, By: d.By, At: d.At, EndedAt: d.EndedAt}
	if d.Outside != nil {
		v.External, v.MachineID, v.SessionID = true, d.Outside.MachineID, d.Outside.SessionID
	} else if d.MachineID != "" {
		v.MachineID = d.MachineID
	}
	return v
}

// directionRoutes: GET /api/v1/assistant/leaders lists every direction, current leaders first, then ended ones, each as
// leader.changed would tell it now. An extension granted leaders.read reads it once to learn the leaders it was not
// told of (installed after they were made); the events keep it up to date from then on.
func (s *Service) directionRoutes() {
	s.handle("GET /api/v1/assistant/leaders", func(w http.ResponseWriter, r *http.Request) {
		supervisionstore.Leaders(s.supervisors(r.Context()), w, r, s.directionList, s.privateSupervisor)
	})
}

func (s *Service) directionList(ctx context.Context) ([]leaderView, error) {
	titles, ok := s.conversationTitles()
	pnames, pok := s.projectNames(ctx, s.directionProjects(ctx)...)
	cfg := s.settings(ctx)
	terms, rank, err := s.supervisors(ctx).Directions(ctx, cfg.Leaders)
	if err != nil {
		return nil, err
	}
	b := &s.directions
	b.mu.Lock()
	if !ok || !s.directionsLocked(ctx) {
		b.mu.Unlock()
		return nil, errors.New("the leaders could not be read")
	}
	list := make([]leaderView, 0, len(b.m))
	if terms == nil {
		for id, d := range b.m {
			list = append(list, directionLeaderView(id, d, titles[id].title, pnames, pok))
		}
	} else {
		for id, term := range terms {
			var d direction
			if detail := b.m[id]; detail != nil {
				d = *detail
			}
			d.Name, d.Notes, d.MachineID, d.At, d.EndedAt = term.Name, term.Notes, term.MachineID, term.CreatedAt, term.EndedAt
			d.Outside = (*directionOutside)(term.Binding)
			list = append(list, directionLeaderView(id, &d, titles[id].title, pnames, pok))
		}
	}
	b.mu.Unlock()
	supervisionstore.SortLeaders(list, rank, func(v leaderView) (string, bool, time.Time) { return v.ID, v.Ended, v.At })
	return list, nil
}

// todoDirectionPolicy returns the auto-review policy configured on the direction supervising t (or inherit "").
func (s *Service) todoDirectionPolicy(_ context.Context, t Todo) assistantwire.AutoReviewPolicy {
	if t.Supervision == nil {
		return assistantwire.AutoReviewPolicyInherit
	}
	if sup := t.Supervision.Supervisor; sup != "" {
		if d := s.directionOf(sup); d != nil {
			return d.AutoReviewPolicy
		}
		if s.agentSupervised(t) {
			if lt, _, _ := s.leaderAbove(t); lt.ID != "" {
				if lt.Supervision != nil && lt.Supervision.Supervisor != "" {
					if d := s.directionOf(lt.Supervision.Supervisor); d != nil {
						return d.AutoReviewPolicy
					}
				} else if d := s.directionOf(lt.Origin); d != nil {
					return d.AutoReviewPolicy
				}
			}
		}
		return assistantwire.AutoReviewPolicyInherit
	}
	if d := s.directionOf(t.Origin); d != nil {
		return d.AutoReviewPolicy
	}
	return assistantwire.AutoReviewPolicyInherit
}

// conversationMachine is where conversation sid runs: machine when the app named one, the main conversation's
// machine for the main one, else the computer that lists it as the assistant's, else its persisted direction
// machine when offline, else the assistant's own.
func (s *Service) conversationMachine(ctx context.Context, sid, machine string) string {
	if machine != "" {
		return machine
	}
	return s.conversationMachineWithSettings(ctx, s.settings(ctx), sid)
}

func (s *Service) conversationMachineWithSettings(ctx context.Context, cfg Settings, sid string) string {
	m, _, _ := s.lookupConversationMachine(ctx, cfg, sid, 0)
	return m
}

func (s *Service) lookupConversationMachine(ctx context.Context, cfg Settings, sid string, mode int) (string, bool, error) {
	find := func(strict bool) ([]proto.Session, bool) {
		if s.devs != nil {
			return swarmboard.CollectSessions(s.strictFleetMachines(), func(m fleetMachine) (string, proto.Session, bool, bool) {
				sess, ok := s.devs.Session(m.ID, sid)
				return m.ID, sess, m.isAssistant(sess) || sess.LogicalPlaceholder && sess.Assistant, ok
			}, s.isAssistantRow, strict)
		}
		return swarmboard.CollectSessions(append([]Device{{ID: cfg.MachineID}}, s.devices(ctx)...), func(d Device) (string, proto.Session, bool, bool) {
			sess, ok := s.session(ctx, d.ID, sid)
			return d.ID, sess, sess.Assistant, d.ID != "" && ok
		}, s.isAssistantRow, strict)
	}
	logical := func() (string, bool, bool) {
		rows, _, err := s.logicalHistory().LogicalIndex()
		if err != nil {
			return "", false, false
		}
		return swarmboard.FindLogical(rows, sid)
	}
	dirM := func() string {
		if d := s.directionOf(sid); d != nil && d.EndedAt == nil && d.Outside == nil {
			return d.MachineID
		}
		return ""
	}
	return swarmboard.ResolveMachine(sid, mode, cfg.Main, cfg.mainRouteMachine(), cfg.BackgroundSupervisor, cfg.BackgroundSupervisorMachineID, cfg.MachineID,
		find, func(rows []proto.Session) []proto.Session { return s.dedupeAssistantConversations(cfg, rows) }, logical,
		dirM, func() string { return s.originMachine(ctx, sid) }, func() string { return s.titleMachine(ctx, sid) },
		func(m string) bool { _, ok := s.device(ctx, m); return ok })
}

type swarmBoardHost struct{ s *Service }

func (h swarmBoardHost) ValidConversationID(id string) bool { return validSessionID(id) }
func (h swarmBoardHost) HiddenFromExtension(ctx context.Context, id string) bool {
	return h.s.feedHiddenFromExtension(ctx, id)
}
func (h swarmBoardHost) ResolveSwarmConversationMachine(ctx context.Context, id string) (string, bool, error) {
	return h.s.lookupConversationMachine(ctx, h.s.settings(ctx), id, swarmboard.ResolveStrict)
}
func (h swarmBoardHost) ReadSwarmBoard(ctx context.Context, machineID string, req proto.SwarmRequest) (proto.SwarmBoard, error) {
	var board proto.SwarmBoard
	return board, h.s.call(ctx, machineID, proto.MethodSessionSwarm, req, &board)
}
func (h swarmBoardHost) WriteSwarmJSON(ctx context.Context, w http.ResponseWriter, id string, value any) {
	h.s.writeConversationJSON(ctx, w, id, value)
}
