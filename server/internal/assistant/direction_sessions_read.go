package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/assistant/sidebar"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	standingComputerOffline = sidebar.ComputerOffline
	standingComputerRemoved = sidebar.ComputerRemoved
	standingListUnknown     = sidebar.ListUnknown
)

// How a session got into a direction: the owner filed it, or the direction's leader conversation opened it.
const (
	directionSourceOwner  = "owner"
	directionSourceLeader = "leader"
)

type directionCandidate struct {
	direction string
	machine   string
	session   string
	title     string
	parent    string // an owner filing's Parent
	source    string
	at        time.Time
}

func (s *Service) serveDirectionRead(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("id")
	if err := s.ensureTodosLoaded(ctx); err != nil {
		directionFilingRefusal(w, r, http.StatusServiceUnavailable, "direction_unavailable", errDirectionUnavailable)
		return
	}
	cfg := s.settings(ctx)
	current := id != "" && id != cfg.Main && slices.Contains(cfg.Leaders, id)
	record, known, ok := s.directions().Snapshot(ctx, id)
	if !ok {
		directionFilingRefusal(w, r, http.StatusServiceUnavailable, "direction_unavailable", errDirectionUnavailable)
		return
	}
	ext := r.Header.Get(RoleHeader) == roleExtension
	if !convpins.CanReadDirection(ext, current, known, record.ConversationOnly, ext && s.directionHiddenFromExtension(ctx, id, record, known), !ext && !current && !known && (s.supervisionRoleOf(ctx, id).IsLeader() || s.ordinarySideEligible(ctx, id))) {
		directionFilingRefusal(w, r, http.StatusNotFound, "direction_not_found", errDirectionNotFound)
		return
	}
	titles, titlesOK := s.titles.Snapshot()
	if !titlesOK {
		directionFilingRefusal(w, r, http.StatusServiceUnavailable, "direction_unavailable", errDirectionUnavailable)
		return
	}
	record.Project = cmp.Or(record.Project, s.convProjects.Project(ctx, s.store(), id))
	projects, projectsOK := s.projectNames(ctx, record.Project)
	all := s.treeTodos()
	if ext && len(all) > 0 {
		ids := make([]string, len(all))
		for i := range all {
			ids[i] = all[i].ID
		}
		hidden := s.todosHidden(ctx, ids, nil)
		all = slices.DeleteFunc(slices.Clone(all), func(t listedTodo) bool { return hidden[t.ID] })
	}
	tb := s.directionOwners(all)
	dirs := tb.resolveEffectiveDirections(all, s.directionNames(ctx, cfg, titles, true))
	out := convpins.NewDirectionRead(id, record.ShownName(titles[id].Title(), projects, projectsOK), record.Project, record.EndedAt, record.Notes, record.NotesAt, record.AutoReviewPolicy, record.Progress, []directionSession{})
	for _, row := range tb.todos {
		if dirs[row.ID] == id && (row.CancelledAt != nil || row.DoneAt != nil && row.ClosedForGood()) {
			out.AddEnded(row.ID, row.Title, row.DoneAt, row.CancelledAt, row.Cancelled())
		}
	}
	if !out.Page(r.URL.Query()) {
		directionFilingRefusal(w, r, http.StatusConflict, "ended_task_not_found", errDirectionEndedTaskCursor)
		return
	}
	if sessions, err := s.directionReadSessions(ctx, cfg, id, ext, nil); err != nil {
		s.logf("direction %s sessions: %v", id, err)
		out.SessionsUnavailable = true
	} else if sessions != nil {
		out.Sessions = sessions
	}
	apierr.WriteJSON(w, out)
}

// directionReadSessions are direction id's sessions, quiet ones included: only its own are placed, and only their
// computers are asked. When ext is true, sessions belonging to spaces hidden from extensions are left out.
func (s *Service) directionReadSessions(ctx context.Context, cfg Settings, id string, ext bool, private func(string) bool) ([]directionSession, error) {
	rules, err := s.directionRulesNow(ctx, cfg)
	if err != nil {
		return nil, err
	}
	records, err := s.directionSessionRecords(ctx)
	if err != nil {
		return nil, err
	}
	look := newDirectionLook(s, nil)
	look.EnableDetailReads()
	look.includeAgent = private != nil
	placed, err := s.directionPlacements(ctx, rules, records, func(d string) bool { return d == id }, look)
	if err != nil {
		return nil, err
	}
	rows := s.taskVisibility().Directions(ctx, look.sessionRows(ctx, placed)[id])
	if private == nil && !ext {
		return rows, nil
	}
	if ext {
		private = func(sp string) bool { return s.trackPolicy(ctx, sp).HidesFromExtensions() }
	}
	visible := rows[:0]
	for _, row := range rows {
		var live *proto.Session
		if c, ok := look.Live(row.MachineID, row.SessionID); ok {
			live = &c
		}
		if (!ext && live != nil && s.hiddenByDirectory(row.MachineID, *live)) ||
			s.directionSessionHidden(ctx, row.SessionID, live, private) {
			continue
		}
		visible = append(visible, row)
	}
	return visible, nil
}

// directionSessionGroups keeps owner filings and implicit placements under current directions and also lets the
// owner tree show sessions opened by main and ordinary conversations.
func (tb *treeBuild) directionSessionGroups(ctx context.Context, rules directionRules, origins map[string]origins.Origin,
	conversations map[string]string, ownerTree bool, look *directionLook) (map[string][]directionSession, error) {
	records, err := tb.s.directionSessionRecords(ctx)
	if err != nil {
		return nil, err
	}
	pinned := func(id string) bool { return slices.Contains(tb.leads, id) }
	opened := func(id string) bool {
		_, active := conversations[id]
		return rules.known[id] && pinned(id) || active || ownerTree && id != "" && id == tb.main
	}
	placed, err := look.place(ctx, rules, records, origins, pinned, opened)
	if err != nil {
		return nil, err
	}
	return look.sessionRows(ctx, placed), nil
}

// treeConversationNames finds the live assistant conversations that could own tasks or directly opened sessions.
// A recorded origin alone is not enough: the user needs a conversation row where its work can appear.
func (tb *treeBuild) treeConversationNames(ctx context.Context, cfg Settings, origins map[string]origins.Origin, look *directionLook) map[string]string {
	wanted := map[string]bool{}
	add := func(id string) {
		if id != "" && id != tb.main && id != cfg.BackgroundSupervisor && !slices.Contains(tb.leads, id) {
			wanted[id] = true
		}
	}
	for _, id := range tb.open {
		t := tb.todos[id].Todo
		if _, nested := tb.workerAt[id]; !nested && tb.directionOf(t) == "" {
			add(cmp.Or(t.ConversationID, t.Origin))
		}
	}
	for _, id := range tb.deferred {
		t := tb.todos[id].Todo
		if tb.directionOf(t) == "" {
			add(cmp.Or(t.ConversationID, t.Origin))
		}
	}
	for _, origin := range origins {
		if origin.Is(conversationhistory.OriginSpawned) {
			add(origin.Ref())
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	archived, err := tb.s.archive().Snapshot(ctx)
	if err != nil {
		tb.result.partial = true
		return nil
	}
	for id := range wanted {
		if archived.Has(id) {
			delete(wanted, id)
		}
	}
	titles, _ := tb.s.titles.Snapshot()
	machines := []string{cfg.MachineID, cfg.MainMachineID}
	for _, id := range slices.Sorted(maps.Keys(wanted)) {
		machines = append(machines, origins[id].Machine(), titles[id].MachineID())
	}
	for _, id := range tb.leads {
		if d := tb.s.directions().Of(id); d != nil && d.Outside == nil {
			machines = append(machines, d.MachineID)
		}
	}
	machines = append(machines, look.ListedMachines()...)
	for _, m := range tb.s.listFleetMachines(true) {
		machines = append(machines, m.ID)
	}
	return look.ConversationNames(ctx, wanted, machines, tb.s.canonical,
		func(machine string) { look.computerState(machine) }, func(id string) string { return titles[id].Title() })
}

// directionRules is what places sessions besides the book and the recorded openers, read once per answer: the
// conversations never placed (directionSpecialSessions), the ids that are or were directions, and the Agents rule 1
// gives to their task. The to-dos are loaded.
type directionRules struct {
	cfg       Settings
	special   map[[2]string]bool
	known     map[string]bool
	followers taskFollowers
}

func (s *Service) directionRulesNow(ctx context.Context, cfg Settings) (directionRules, error) {
	special, known, err := s.directionSpecialSessions(ctx, cfg)
	if err != nil {
		return directionRules{}, err
	}
	return directionRules{cfg: cfg, special: special, known: known, followers: s.todos.taskFollowers(s.canonical)}, nil
}

// directionPlacements places the filed and leader-opened sessions of the directions keep accepts, by the rules of
// #11391, first match wins, never by folder or project and never by a model: (1) an Agent on an open supervised task,
// or a sub-agent session under one, follows its task and is placed here in no direction; (2) the owner's filing (the
// session's one entry, directionEntries; an empty one keeps it on its own); (3) a conversation a direction's leader
// conversation opened. A leader conversation, the main conversation, the background supervisor and a deleted
// conversation are never placed. The read, the write's limit and the tree all place sessions here; look lists the
// computers of the placed sessions, once each.
func (s *Service) directionPlacements(ctx context.Context, rules directionRules, records map[string]directionFiling,
	keep func(direction string) bool, look *directionLook) ([]directionCandidate, error) {
	opened, err := s.directionOrigins(ctx)
	if err != nil {
		return nil, err
	}
	return look.place(ctx, rules, records, opened, keep, func(id string) bool { return rules.known[id] && keep(id) })
}

func (look *directionLook) place(ctx context.Context, rules directionRules, records map[string]directionFiling,
	origins map[string]origins.Origin, keep, opened func(string) bool) ([]directionCandidate, error) {
	s := look.s
	entries := s.directionEntries(records)
	var candidates []directionCandidate
	for _, k := range slices.SortedFunc(maps.Keys(entries), directionKeyOrder) {
		e := entries[k]
		if !e.live() || e.Direction == "" || !keep(e.Direction) || rules.special[k] {
			continue
		}
		candidates = append(candidates, directionCandidate{direction: e.Direction, machine: k[0], session: k[1], title: e.Title,
			parent: e.Parent, source: directionSourceOwner, at: e.At})
	}
	for _, sid := range slices.Sorted(maps.Keys(origins)) {
		origin := origins[sid]
		if !origin.Is(conversationhistory.OriginSpawned) || !opened(origin.Ref()) {
			continue
		}
		k := [2]string{s.canonical(cmp.Or(origin.Machine(), rules.cfg.MachineID)), sid}
		if e, filed := entries[k]; filed && e.live() || rules.special[k] {
			continue
		}
		candidates = append(candidates, directionCandidate{direction: origin.Ref(), machine: k[0], session: sid,
			source: directionSourceLeader, at: origin.Since()})
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	deleted, err := s.directionDeleted(ctx)
	if err != nil {
		return nil, err
	}
	placed := candidates[:0]
	for _, c := range candidates {
		k := [2]string{c.machine, c.session}
		if deleted[k] {
			continue
		}
		look.List(ctx, c.machine)
		row, listed := look.Row(c.machine, c.session)
		parent := look.Parent(c.machine, c.session, c.parent)
		if !slices.ContainsFunc(directionSessionIDsOf(c.session, listed, row), func(id string) bool {
			return rules.followers.follows([2]string{c.machine, id}, parent)
		}) {
			placed = append(placed, c)
		}
	}
	return placed, nil
}

func directionKeyOrder(a, b [2]string) int { return convpins.DirectionKeyOrder(a, b) }

// directionDeleted are the deleted assistant conversations, by canonical computer and id: the deletion record read
// once, whichever computer a conversation was on.
func (s *Service) directionDeleted(ctx context.Context) (map[[2]string]bool, error) {
	rows, err := s.deletedConversationRows(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[[2]string]bool, len(rows))
	for _, row := range rows {
		out[[2]string{s.canonical(row.Machine), row.ID}] = true
	}
	return out, nil
}

// directionHeld is how many sessions the owner filed direction holds besides session except, as the read places them
// (the write's limit, with the book as records has it and the computers as look has them).
func (s *Service) directionHeld(ctx context.Context, rules directionRules, records map[string]directionFiling, direction string,
	except [2]string, look *directionLook) (int, error) {
	placed, err := s.directionPlacements(ctx, rules, records, func(d string) bool { return d == direction }, look)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, c := range placed {
		if c.source == directionSourceOwner && [2]string{c.machine, c.session} != except {
			n++
		}
	}
	return n, nil
}

type directionLook struct {
	*sidebar.DirectionLookup
	s            *Service
	computer     map[string]directionComputer
	includeAgent bool
}

// directionComputer is how a computer stands for the sessions on it. state is "" when it is one of this manager's
// computers and connected, standingComputerOffline or standingComputerRemoved; listed: its list is its node's
// (standingListUnknown when not); until: it is shown as before until then while its node is away (zero: it is not).
type directionComputer struct {
	state  string
	listed bool
	until  time.Time
}

func newDirectionLook(s *Service, tb *treeBuild) *directionLook {
	var rows map[[2]string]proto.Session
	var listed map[string]bool
	if tb != nil {
		rows, listed = tb.sessions, tb.listed
	}
	archived := func(ctx context.Context, machine, id string) bool {
		row, ok, _ := s.archivedRow(ctx, machine, id)
		return ok && row.Archived || s.archive().Has(id)
	}
	lookup := sidebar.NewDirectionLookup(rows, listed, s.sessions, s.directionSessionInfo, archived, ErrNoDevice)
	return &directionLook{DirectionLookup: lookup, s: s, computer: map[string]directionComputer{}, includeAgent: tb != nil}
}

// wake is the earliest time after now a computer asked stops being shown as before (zero: none will): what places
// sessions there may read otherwise then, and nothing tells the manager (directionTreeAt).
func (l *directionLook) wake(now time.Time) time.Time {
	var at time.Time
	for _, c := range l.computer {
		if c.until.After(now) && (at.IsZero() || c.until.Before(at)) {
			at = c.until
		}
	}
	return at
}

func (l *directionLook) computerState(machine string) directionComputer {
	if c, ok := l.computer[machine]; ok {
		return c
	}
	c := l.s.computerState(machine)
	l.computer[machine] = c
	return c
}

// computerState is how machine stands, from the devices: connected or not is the computer's own connection (online or
// reachable, the readiness check's rule), never whether its list could be read, since the manager answers a computer
// that left from what it last listed. While the devices still show a computer as before (its reconnect grace, a warm
// start, a resident's reload) it counts as connected with its last list, as everywhere else in the fleet, and the tree
// is built again when that ends (wake). Without the manager's own fleet (a hub answers the lists) its list decides
// (standing).
func (s *Service) computerState(machine string) directionComputer {
	c := directionComputer{listed: true}
	if s.fleetOn() {
		d, ok := s.devs.Summary(machine)
		switch {
		case !ok:
			c.state = standingComputerRemoved
		case d.StatusTimedOut && !d.Reachable:
			c.state = sidebar.ListUnknown
		case !d.Online && !d.Reachable:
			c.state = standingComputerOffline
		}
		if shown, ok := s.devs.Shown(machine); ok {
			c.listed, c.until = shown.Listed, shown.Until
		}
	}
	return c
}

// sessionRows are the placed sessions' rows by direction, in computer and session order.
func (l *directionLook) sessionRows(ctx context.Context, placed []directionCandidate) map[string][]directionSession {
	titles, _ := l.s.titles.Snapshot()
	groups := map[string][]directionSession{}
	for _, c := range placed {
		state, live, found, deleted := l.Standing(ctx, c.machine, c.session, func(machine string) (string, bool) {
			computer := l.computerState(machine)
			return computer.state, computer.listed
		})
		if deleted {
			continue
		}
		if state == "" {
			state = todoruntime.ShownState(live)
		}
		at := c.at.UTC()
		row := directionSession{MachineID: c.machine, SessionID: c.session, Title: c.title, Source: c.source, At: &at, State: state}
		row.BackgroundWaiting = found && sidebar.SessionBackgroundWaiting(state, &live)
		if l.includeAgent {
			row.Agent, row.Assistant = live.Agent, c.source == directionSourceLeader && live.Assistant
		}
		if found && (row.Title == "" || c.source == directionSourceLeader) {
			row.Title = live.Title
		}
		if row.Title == "" {
			row.Title = titles[c.session].Title()
		}
		groups[c.direction] = append(groups[c.direction], row)
	}
	convpins.DirectionSortSessions(groups, func(s directionSession) [2]string { return [2]string{s.MachineID, s.SessionID} })
	return groups
}

func (tb *treeBuild) directionTreeSessionRows(groups map[string][]directionSession, tree directionTree) {
	onTask := map[[2]string]bool{}
	var mark func([]treeAgent)
	mark = func(agents []treeAgent) {
		for _, a := range agents {
			onTask[[2]string{tb.s.canonical(a.MachineID), a.SessionID}] = true
			mark(a.Children)
		}
	}
	for _, d := range slices.Concat(tree.Directions, tree.Conversations) {
		for _, t := range d.Tasks {
			mark(t.Agents)
		}
	}
	convpins.DirectionFilterTreeSessions(groups, onTask,
		func(s directionSession) [2]string { return [2]string{s.MachineID, s.SessionID} },
		func(s directionSession) bool { return s.State == proto.StateWorking || s.State == proto.StateNeedsYou },
	)
}

func (s *Service) toolDirectionGet(ctx context.Context, self string, args json.RawMessage, allowWorkspaces bool) (string, error) {
	cfg := s.settings(ctx)
	id, err := convpins.DirectionGetID(args, self, cfg.Main, func(id string) bool { return s.isLeader(ctx, id) })
	if err != nil {
		return "", err
	}
	d, known, ok := s.directions().Snapshot(ctx, id)
	if !ok {
		return "", errDirectionUnavailable
	}
	private := func(space string) bool {
		return s.privateSupervisor(ctx, space) || s.trackPolicy(ctx, space).DeniesMainRead()
	}
	seat, _ := s.activeSupervisor(ctx, id)
	if (!known && !s.isLeader(ctx, id)) || s.directionHidden(ctx, id, d, known, private) ||
		(seat.IsSpace() && private(seat.Space)) || (d.Outside != nil && s.noticePrivate(ctx, "", id)) {
		return "", convpins.ErrDirectionDenied
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return "", err
	}
	names := s.todoDirectionLabels(ctx, cfg)
	project := cmp.Or(d.Project, s.convProjects.Project(ctx, s.store(), id))
	name := cmp.Or(names[id], s.leaderNames(ctx, []string{id})[id])
	out := convpins.NewDirectionOverview(id, name, project, d.Notes, d.AutoReviewPolicy, d.EndedAt)
	out.SetProgress(d.Progress)
	if d.Project != "" {
		if kb, err := s.knowledge.Get(ctx); err == nil && kb != nil {
			if p, ok := kbProjectBySlug(kb, d.Project); ok {
				out.ProjectDirs(p.Dirs, private)
			}
		}
	}
	out.SetProjectWorkspaces(s.knowledge.ProjectWorkspaces(ctx, project, allowWorkspaces))
	sessions, err := s.directionReadSessions(ctx, cfg, id, false, private)
	if err != nil {
		return "", err
	}
	for _, r := range sessions {
		out.AddSession(r.MachineID, r.SessionID, r.Title, r.Agent, r.Assistant, r.State, r.Source)
	}
	all := s.directionTreeTodos()
	tb := s.directionOwners(all)
	dirs := tb.resolveEffectiveDirections(all, names)
	var ids []string
	for _, t := range all {
		if dirs[t.ID] == id && !t.ClosedForGood() && !t.Cancelled() {
			ids = append(ids, t.ID)
		}
	}
	verdicts := s.todoVerdictsFor(ctx, ids, nil, nil, func(p sceneuse.TrackPolicy) bool { return p.DeniesMainRead() || p.HidesFromExtensions() })
	for _, key := range ids {
		t := tb.todos[key]
		if v, ok := verdicts[key]; !ok || v != todoShown {
			continue
		}
		if space, ok := s.anchorTodoSpace(ctx, t.ID); !ok || private(space) {
			continue
		}
		if !out.AddTask(t.ID, t.Title, cmp.Or(string(t.Phase), t.Stage, "unknown"),
			t.PRURL, string(observedRepositoryTaskLinkState(t.Todo, t.PRURL))) {
			break
		}
	}
	if err := out.Deliveries(ctx, s.openTodoRepositories, s.listTaskLinks); err != nil {
		return "", err
	}
	return out.Result(ctx, s.schedule(), s.location(ctx), private)
}
