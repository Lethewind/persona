package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/sidebar"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/roundread"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The direction tree (#4352, docs/assistant/unified-entry.md "The direction tree") is the single grouping
// and task-state projection for GET /api/v1/assistant/directions/tree: open tasks (including quiet tasks)
// placed under current directions, active originating conversations (when conversation_homes=1), or the
// secretary, ordered needs_you/review/stuck/working/waiting/planned with workers nested under their leader
// Agent and activity following working sessions (#6626). Clients are notified via {"type":"directions"}.

// The tree's task states, in the order a direction lists them.
const (
	treeNeedsYou = "needs_you"
	treeReview   = "review"
	treeStuck    = "stuck"
	treeWorking  = "working"
	treeWaiting  = "waiting"
	treePlanned  = "planned"
)

var treeStates = []string{treeNeedsYou, treeReview, treeStuck, treeWorking, treeWaiting, treePlanned}

const (
	sourceSpawned          = "spawned"   // to-do Agent spawned by another Agent of the to-do (via="<machine>/<session>")
	directionTreeSettle    = time.Second // settle window before rebuilding and comparing the tree
	directionTreeMaxBuilds = 2           // max rebuild attempts per read before serving the latest build and rescheduling
)

// directionTree is GET /api/v1/assistant/directions/tree.
type directionTree struct {
	Directions       []treeDirection                  `json:"directions"`
	Conversations    []treeDirection                  `json:"conversations,omitempty"`
	SpaceSupervisors []wire.SpaceSupervisorProjection `json:"space_supervisors,omitempty"`
}

// treeDirection is one direction, an ordinary conversation, or the secretary group (Secretary; ID the main
// conversation's, Name "").
type treeDirection struct {
	ID        string             `json:"id"`
	Name      string             `json:"name"`
	Secretary bool               `json:"secretary,omitempty"`
	External  bool               `json:"external,omitempty"`
	MachineID string             `json:"machine_id,omitempty"`
	SessionID string             `json:"session_id,omitempty"`
	Counts    treeCounts         `json:"counts"`
	Running   bool               `json:"running"` // sent false too, so a client tells a hub without it (it reads counts.working then)
	Tasks     []treeTask         `json:"tasks"`
	Sessions  []directionSession `json:"sessions,omitempty"`
}

type treeCounts = wire.SupervisorProjectionCounts

// treeTask is one open task of a direction.
type treeTask struct {
	ID          string                     `json:"id"`
	Title       string                     `json:"title"`
	State       string                     `json:"state"`
	Reason      assistantwire.TodoReason   `json:"reason,omitempty"`
	WaitKind    assistantwire.TodoWaitKind `json:"wait_kind,omitempty"`
	Agents      []treeAgent                `json:"agents"`
	Responsible *TodoResponsible           `json:"responsible,omitempty"`
	last        time.Time                  // its latest activity (the SOP's), for the order
}

// treeAgent is one Agent of a task, or one under another Agent: State is the session's state as the apps get it on
// its row ("" when the session was not found).
type treeAgent struct {
	MachineID string      `json:"machine_id"`
	SessionID string      `json:"session_id"`
	Title     string      `json:"title"`
	Agent     string      `json:"agent"`
	State     string      `json:"state"`
	Children  []treeAgent `json:"children,omitempty"`
}

// directionTreeBook is what the apps were last told the tree is (its digest), and the scheduled compare.
type directionTreeBook struct {
	mu      sync.Mutex
	armed   bool
	told    bool
	digest  [sha256.Size]byte
	after   func(d time.Duration, f func()) // tests: a fake clock
	run     sync.Mutex                      // one build at a time
	busy    bool
	pending bool // changes or a clock deadline during the current comparison
	gen     uint64
	latest  *directionTreeResult
	timer   *time.Timer    // a real-clock comparison not yet run (tests can stop it during teardown)
	runs    sync.WaitGroup // scheduled real-clock comparisons; fixtures wait before closing their store
	// wake, wakeTimer: the next time-derived change the tree may contain.
	wake      time.Time
	wakeTimer *time.Timer
	// sessions and machines: the directions' sessions in the tree told last, and their computers (directionSessionsOn).
	// A build that cannot place sessions keeps those (directionTree).
	sessions map[string][]directionSession
	machines map[string]bool
}

type directionTreeResult struct {
	gen       uint64
	body      []byte
	legacy    []byte
	digest    [sha256.Size]byte
	until     time.Time
	computers map[string]directionComputer
	projects  []string
	names     map[string]string
	namesOK   bool
	partial   bool
	sessions  map[string][]directionSession
	machines  map[string]bool
}

// directionTreeRoutes: GET /api/v1/assistant/directions/tree is the tree as it is now.
func (s *Service) directionTreeRoutes() {
	s.handle("GET /api/v1/assistant/directions/tree", func(w http.ResponseWriter, r *http.Request) {
		if !s.todosReadable(r.Context(), w) {
			return
		}
		ctx, now, hot, err := todolist.ParseContext(r.Context(), time.Now(), r.URL.Query().Get("closed_window"))
		if err != nil {
			apierr.WriteCode(w, http.StatusBadRequest, "invalid_closed_window", err)
			return
		}
		_, scoped := ctx.Value(extensionReaderKey{}).(extensionGrant)
		if hot || scoped {
			tree := s.directionTree(ctx, now)
			if !scoped && r.URL.Query().Get("conversation_homes") == "1" {
				apierr.WriteJSON(w, tree)
			} else {
				apierr.WriteJSON(w, tree.legacyProjection())
			}
			return
		}
		result := s.directionTreeRead(ctx)
		if result == nil {
			err := ctx.Err()
			status := http.StatusServiceUnavailable
			if errors.Is(err, context.DeadlineExceeded) {
				status = http.StatusGatewayTimeout
			} else if err == nil {
				err = errors.New("direction tree unavailable")
			}
			apierr.Write(w, status, err)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		body := result.legacy
		if r.URL.Query().Get("conversation_homes") == "1" {
			body = result.body
		}
		_, _ = w.Write(body)
	})
}

// directionTreeSoon schedules a settled rebuild after snapshot, to-do, or session changes.
func (s *Service) directionTreeSoon() {
	b := &s.dtree
	b.mu.Lock()
	b.gen++
	s.directionTreeScheduleLocked()
	b.mu.Unlock()
}

func (s *Service) directionTreeScheduleLocked() {
	b := &s.dtree
	if b.armed || s.runCtx().Err() != nil {
		return
	}
	if b.busy {
		b.pending = true
		return
	}
	b.armed = true
	after := b.after
	if after != nil {
		after(directionTreeSettle, func() { s.directionTreeSync(context.Background()) })
		return
	}
	b.runs.Add(1)
	b.timer = time.AfterFunc(directionTreeSettle, func() {
		defer b.runs.Done()
		b.mu.Lock()
		b.timer = nil
		b.mu.Unlock()
		s.directionTreeSync(context.Background())
	})
}

// directionTreeSessions schedules a rebuild when machine d can affect an open task or direction session.
// directionTreeStop stops the tree's pending timers and waits for a comparison already running.
func (s *Service) directionTreeStop() {
	b := &s.dtree
	b.mu.Lock()
	if b.timer != nil && b.timer.Stop() {
		b.runs.Done()
		b.armed = false
	}
	b.timer = nil
	if b.wakeTimer != nil {
		b.wakeTimer.Stop()
	}
	b.wakeTimer, b.wake = nil, time.Time{}
	b.mu.Unlock()
	b.runs.Wait()
}

func (s *Service) directionTreeSessions(d DeviceSessions) {
	if s.todoRunsOn(d.MachineID) || s.directionSessionsOn(context.Background(), d.MachineID, d.Sessions) {
		s.directionTreeSoon()
	}
}

// directionSessionsOn reports whether machine may hold a session visible on the display tree.
func (s *Service) directionSessionsOn(ctx context.Context, machine string, list []proto.Session) bool {
	machine = s.canonical(machine)
	if s.directionTreeMachine(machine) {
		return true
	}
	cfg := s.settings(ctx)
	current := func(id string) bool { return id != "" && id != cfg.Main && slices.Contains(cfg.Leaders, id) }
	if records, err := s.directionSessionRecords(ctx); err == nil {
		for k, e := range s.directionEntries(records) {
			if k[0] == machine && e.live() && current(e.Direction) {
				return true
			}
		}
	}
	if len(list) == 0 {
		return false
	}
	var opened []string // the recorded machines of sessions a conversation opened
	o := &s.origins
	o.mu.Lock()
	if s.originsLocked(ctx) {
		for i := range list {
			if origin := o.m[list[i].SessionID]; origin != nil && origin.Origin == OriginSpawned && origin.Ref != "" && origin.Ref != cfg.BackgroundSupervisor {
				opened = append(opened, cmp.Or(origin.MachineID, cfg.MachineID))
			}
		}
	}
	o.mu.Unlock()
	return slices.ContainsFunc(opened, func(m string) bool { return s.canonical(m) == machine })
}

func (s *Service) directionTreeMachine(machine string) bool {
	b := &s.dtree
	b.mu.Lock()
	defer b.mu.Unlock()
	seen := b.machines[machine]
	if b.latest != nil {
		_, placed := b.latest.computers[machine]
		seen = seen || placed
	}
	return seen
}

// directionTreeSync rebuilds and broadcasts {"type":"directions"} when the digest changes after to-dos load.
func (s *Service) directionTreeSync(ctx context.Context) {
	b := &s.dtree
	b.mu.Lock()
	b.armed = false
	if b.busy {
		b.pending = true
		b.mu.Unlock()
		return
	}
	b.busy = true
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.busy = false
		if b.pending {
			b.pending = false
			s.directionTreeScheduleLocked()
		}
		b.mu.Unlock()
	}()
	if !s.todosLoaded() {
		return
	}
	result := s.directionTreeRead(ctx)
	if result == nil {
		return
	}
	b.mu.Lock()
	if b.gen != result.gen || b.latest != result {
		s.directionTreeScheduleLocked()
		b.mu.Unlock()
		return
	}
	same := b.told && b.digest == result.digest
	b.digest, b.told, b.sessions, b.machines = result.digest, true, result.sessions, result.machines
	b.mu.Unlock()
	if !same {
		s.broadcastEvent(ctx, assistantwire.ChangedEvent{Type: assistantwire.DirectionsChanged})
	}
}

// directionTreeRead shares the wire payload between reads and syncs, bounding retries under continuous invalidations.
func (s *Service) directionTreeRead(ctx context.Context) *directionTreeResult {
	b := &s.dtree
	if result := s.directionTreeCached(ctx); result != nil {
		return result
	}
	b.mu.Lock()
	wantGen := b.gen
	b.mu.Unlock()
	b.run.Lock()
	defer b.run.Unlock()
	for attempt := 0; ctx.Err() == nil; attempt++ {
		if result := s.directionTreeCached(ctx); result != nil {
			return result
		}
		b.mu.Lock()
		latest, gen := b.latest, b.gen
		b.mu.Unlock()
		if attempt == 0 && latest != nil && latest.gen >= wantGen && latest.gen != gen && s.directionTreeCurrent(ctx, latest, time.Now()) && ctx.Err() == nil {
			return latest
		}
		result := s.buildDirectionTreeResult(ctx, time.Now(), gen)
		if result == nil || ctx.Err() != nil {
			return nil
		}
		b.mu.Lock()
		expired := !result.until.IsZero() && !time.Now().Before(result.until)
		stale := gen != b.gen || expired
		if stale && attempt+1 < directionTreeMaxBuilds {
			b.mu.Unlock()
			continue
		}
		if !stale {
			b.latest = result
			if latest != nil && latest.gen == gen && b.told && b.digest != result.digest {
				s.directionTreeScheduleLocked()
			}
			s.directionTreeAtLocked(result.until)
		} else {
			if !expired && (b.latest == nil || result.gen > b.latest.gen) {
				b.latest = result
			}
			s.directionTreeScheduleLocked()
		}
		b.mu.Unlock()
		return result
	}
	return nil
}

func (s *Service) directionTreeCached(ctx context.Context) *directionTreeResult {
	b := &s.dtree
	b.mu.Lock()
	latest, gen := b.latest, b.gen
	b.mu.Unlock()
	if latest == nil || latest.gen != gen || !s.directionTreeCurrent(ctx, latest, time.Now()) || ctx.Err() != nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if latest != b.latest || gen != b.gen || !latest.until.IsZero() && !time.Now().Before(latest.until) {
		return nil
	}
	return latest
}

func (s *Service) directionTreeCurrent(ctx context.Context, result *directionTreeResult, now time.Time) bool {
	if result.partial || !result.until.IsZero() && !now.Before(result.until) {
		return false
	}
	for machine, was := range result.computers {
		if s.computerState(machine) != was {
			return false
		}
	}
	if len(result.projects) == 0 {
		return true
	}
	names, ok := s.projectNames(ctx, result.projects...)
	return ok == result.namesOK && maps.Equal(names, result.names)
}

func (s *Service) buildDirectionTreeResult(ctx context.Context, now time.Time, gen uint64) *directionTreeResult {
	tree, result := s.directionTreeWake(ctx, now)
	raw, err := json.Marshal(tree)
	if err != nil {
		return nil
	}
	legacy, err := json.Marshal(tree.legacyProjection())
	if err != nil {
		return nil
	}
	result.gen, result.digest, result.body = gen, sidebar.DirectionTreeDigest(raw, legacy), append(raw, '\n')
	result.legacy = append(legacy, '\n')
	result.sessions, result.machines = map[string][]directionSession{}, map[string]bool{}
	for _, direction := range slices.Concat(tree.Directions, tree.Conversations) {
		if len(direction.Sessions) > 0 {
			result.sessions[direction.ID] = direction.Sessions
		}
		for _, session := range direction.Sessions {
			result.machines[session.MachineID] = true
		}
	}
	return &result
}

// legacyProjection maps the tree to the pinned-directions + secretary shape from the same build.
func (tree directionTree) legacyProjection() directionTree {
	out := directionTree{Directions: slices.Clone(tree.Directions), SpaceSupervisors: tree.SpaceSupervisors}
	for i := range out.Directions {
		d := &out.Directions[i]
		if d.Secretary {
			d.Sessions = nil
			if len(tree.Conversations) > 0 {
				d.Tasks = slices.Clone(d.Tasks)
				for _, chat := range tree.Conversations {
					d.Tasks = append(d.Tasks, chat.Tasks...)
					for _, task := range chat.Tasks {
						supervisionstore.AddTreeCount(&d.Counts, task.State)
					}
					d.Counts.UserCheck += chat.Counts.UserCheck
				}
				d.sortTasks()
			}
		} else {
			d.Sessions = slices.Clone(d.Sessions)
			for j := range d.Sessions {
				d.Sessions[j].Agent = ""
				d.Sessions[j].Assistant = false
			}
		}
		d.Running = slices.ContainsFunc(d.Tasks, func(t treeTask) bool { return treeRunning(t.Agents) })
	}
	return out
}

// currentLeaders are the current leaders (assistant.leaders without the main conversation) in Settings.Leaders order,
// and their names as GET /api/v1/assistant/leaders gives them.
func (s *Service) currentLeaders(ctx context.Context, cfg Settings) ([]string, map[string]string) {
	pnames, pok := s.projectNames(ctx, s.directionProjects(ctx)...)
	return s.currentLeadersNamed(ctx, cfg, pnames, pok)
}

func (s *Service) currentLeadersNamed(ctx context.Context, cfg Settings, pnames map[string]string, pok bool) ([]string, map[string]string) {
	titles, _ := s.conversationTitles()
	ids := make([]string, 0, len(cfg.Leaders))
	names := make(map[string]string, len(cfg.Leaders))
	b := &s.directions
	b.mu.Lock()
	loaded := s.directionsLocked(ctx)
	for _, id := range cfg.Leaders {
		if id == "" || id == cfg.Main {
			continue
		}
		if _, seen := names[id]; seen {
			continue
		}
		name := directionName(nil, titles[id].title, "")
		if d := b.m[id]; loaded && d != nil {
			name = nameOf(d, titles[id].title, pnames, pok)
		}
		ids = append(ids, id)
		names[id] = name
	}
	b.mu.Unlock()
	return ids, names
}

// directionTree builds the tree from the to-dos and their Agents' sessions now (each machine asked once).
func (s *Service) directionTree(ctx context.Context, now time.Time) directionTree {
	out, _ := s.directionTreeWake(ctx, now)
	return out
}

// directionTreeWake builds the tree with the dependencies and deadlines needed to reuse it.
func (s *Service) directionTreeWake(ctx context.Context, now time.Time) (directionTree, directionTreeResult) {
	tb, cfg, names := s.directionTreeParts(ctx, now)
	look := newDirectionLook(s, tb)
	rules, rulesErr := s.directionRulesNow(ctx, cfg)
	origins, originErr := s.directionOriginRecords(ctx)
	// Extension reads retain their existing projection. Ordinary conversation titles and sessions belong to the owner tree.
	_, scoped := ctx.Value(extensionReaderKey{}).(extensionGrant)
	var conversations map[string]string
	if rulesErr == nil && !scoped {
		conversations = tb.treeConversationNames(ctx, cfg, origins, look)
	}
	out := tb.tree(names, conversations)
	for i := range out.Directions {
		if d := s.directionOf(out.Directions[i].ID); d != nil && d.Outside != nil {
			out.Directions[i].External = true
			out.Directions[i].MachineID = d.Outside.MachineID
			out.Directions[i].SessionID = d.Outside.SessionID
		}
	}
	var groups map[string][]directionSession
	err := errors.Join(rulesErr, originErr)
	if err == nil {
		groups, err = tb.directionSessionGroups(ctx, rules, origins, conversations, !scoped, look)
	}
	if err != nil {
		// Keep last-known direction sessions when placement could not be read, minus current task followers.
		s.logf("direction sessions: %v", err)
		groups = tb.directionLastSessions(s.taskFollowers())
		tb.result.partial = true
	}
	tb.directionTreeSessionRows(groups, out)
	for i := range out.Directions {
		d := &out.Directions[i]
		if !scoped || !d.Secretary {
			d.setSessions(groups[d.ID])
		}
	}
	for i := range out.Conversations {
		d := &out.Conversations[i]
		d.setSessions(groups[d.ID])
	}
	out.Conversations = slices.DeleteFunc(out.Conversations, func(d treeDirection) bool { return len(d.Tasks) == 0 && len(d.Sessions) == 0 })
	seats, readErr := s.supervisors(ctx).Spaces(ctx)
	if !scoped {
		if len(seats) > 0 {
			projected := *tb
			projected.leads, projected.effectiveDirs = nil, map[string]string{}
			spaceNames := map[string]string{}
			for _, seat := range seats {
				projected.leads = append(projected.leads, seat.ID)
				spaceNames[seat.ID] = seat.Name
				for _, id := range tb.open {
					if tb.taskOwner(tb.todos[id].Todo) == seat.ID || s.governsSpaceTask(ctx, seat.ID, tb.todos[id].Todo) {
						projected.effectiveDirs[id] = seat.ID
					}
				}
			}
			groups := projected.tree(spaceNames, nil).Directions
			out.SpaceSupervisors, err = supervisionstore.SpaceTrees(ctx, seats, groups[:len(seats)], s.privateSupervisor, func(key string) *wire.SupervisorProjectionProgress {
				s.lreports.mu.Lock()
				defer s.lreports.mu.Unlock()
				if !s.leaderReportsLocked(ctx) {
					return nil
				}
				p, ok := s.lreports.told.Progress[key]
				if !ok {
					return nil
				}
				return &wire.SupervisorProjectionProgress{Reached: p.Reached, Doing: p.Doing, NeedsYou: p.NeedsYou, Links: slices.Clone(p.Links), At: p.At}
			})
		}
		tb.result.partial = tb.result.partial || readErr != nil || err != nil
	}
	// Filter all legacy homes together; legacyProjection only sees this sanitized tree.
	hiddenSessions, hiddenTasks := map[string]bool{}, map[string]bool{}
	for _, seat := range seats {
		if s.privateSupervisor(ctx, seat.Space) {
			hiddenSessions[seat.ID] = true
		}
	}
	var privacyIDs []string
	for _, task := range tb.todos {
		privacyIDs = append(privacyIDs, fleetinventory.TaskPrivacyIDs(task.Origin, task.ConversationID, task.Agents, func(a TodoAgent) string { return a.SessionID })...)
	}
	for key := range tb.sessions {
		privacyIDs = append(privacyIDs, key[1])
	}
	for _, rows := range [][]treeDirection{out.Directions, out.Conversations} {
		for _, row := range rows {
			privacyIDs = append(privacyIDs, row.ID)
			for _, session := range row.Sessions {
				privacyIDs = append(privacyIDs, session.SessionID)
			}
		}
	}
	if snap := s.todoIndexSnapshot(); snap.HasClosedAgentIndex() {
		var closedIDs map[string]bool
		noteSess := func(sid string) bool {
			for _, cid := range snap.ClosedTodosForSession(sid) {
				if _, inTree := tb.todos[cid]; !inTree {
					if closedIDs == nil {
						closedIDs = map[string]bool{}
					}
					closedIDs[cid] = true
				}
			}
			return false
		}
		visitTreeRows(out.Directions, nil, noteSess)
		visitTreeRows(out.Conversations, nil, noteSess)
		if len(closedIDs) > 0 {
			s.todos.mu.RLock()
			closedIDs = fleetinventory.ExpandDirectionTreeIDs(slices.Collect(maps.Keys(closedIDs)), func(id string, add func(string)) {
				t := s.todos.todos[id]
				if t == nil || t.Supervision == nil {
					return
				}
				if m, sid, ok := parseLeaderRef(t.Supervision.Supervisor); ok {
					for _, lid := range snap.LeaderTodos(s.canonical(m), sid) {
						add(lid)
					}
				}
			})
			for cid := range closedIDs {
				if ct := s.todos.todos[cid]; ct != nil {
					cp := copyTodoLocked(ct)
					privacyIDs = append(privacyIDs, fleetinventory.TaskPrivacyIDs(cp.Origin, cp.ConversationID, cp.Agents, func(a TodoAgent) string { return a.SessionID })...)
					if _, inTree := tb.todos[cid]; !inTree {
						tb.index(listedTodo{Todo: cp})
					}
				}
			}
			s.todos.mu.RUnlock()
		}
	}
	spaces := s.conversationSpaces(ctx, privacyIDs)
	markHidden := func(id string, task Todo) {
		space := spaces[cmp.Or(task.ConversationID, task.Origin)].space
		if hiddenSessions[tb.taskOwner(task)] || s.privateSupervisor(ctx, space) {
			hiddenTasks[id] = true
			for _, agent := range task.Agents {
				hiddenSessions[agent.SessionID] = true
			}
		}
	}
	for id, task := range tb.todos {
		markHidden(id, task.Todo)
	}
	hidden := func(id string) bool {
		if hiddenSessions[id] {
			return true
		}
		space, exists := spaces[id]
		if !exists {
			space = s.conversationSpaces(ctx, []string{id})[id]
			spaces[id] = space
		}
		return s.privateSupervisor(ctx, space.space)
	}
	userCheck := func(id string) bool { return isUserCheck(tb.todos[id]) }
	redactErr, redacted := error(nil), false
	if visitTreeRows(out.Directions, hiddenTasks, hidden) {
		out.Directions, redactErr = supervisionstore.RedactLegacyGroups(out.Directions, hiddenTasks, hidden, userCheck)
		redacted = true
	}
	if redactErr == nil && visitTreeRows(out.Conversations, hiddenTasks, hidden) {
		out.Conversations, redactErr = supervisionstore.RedactLegacyGroups(out.Conversations, hiddenTasks, hidden, userCheck)
		redacted = true
	}
	if redactErr != nil || readErr != nil {
		out.Directions, out.Conversations = []treeDirection{}, nil
		tb.result.partial = true
	}
	if redacted {
		for _, rows := range [][]treeDirection{out.Directions, out.Conversations} {
			for i := range rows {
				for j := range rows[i].Tasks {
					rows[i].Tasks[j].last = tb.placed[rows[i].Tasks[j].ID].Last
				}
			}
		}
	}
	out.Conversations = slices.DeleteFunc(out.Conversations, func(d treeDirection) bool { return len(d.Tasks) == 0 && len(d.Sessions) == 0 })
	tb.result.computers = look.computer
	tb.result.partial = tb.result.partial || look.Partial()
	tb.noteTreeDeadline(look.wake(tb.now))
	tb.treeDeadlines()
	return out, tb.result
}

// directionLastSessions are the directions' sessions in the tree told last, copied, without those that follow a task
// now (followers, a sub-agent session by its parent as this build lists it).
func (tb *treeBuild) directionLastSessions(followers taskFollowers) map[string][]directionSession {
	b := &tb.s.dtree
	b.mu.Lock()
	last := b.sessions
	b.mu.Unlock()
	groups := make(map[string][]directionSession, len(last))
	for id, sessions := range last {
		for _, session := range sessions {
			k := [2]string{session.MachineID, session.SessionID}
			if !followers.follows(k, func(sid string) string { return tb.sessions[[2]string{k[0], sid}].ParentSessionID }) {
				groups[id] = append(groups[id], session)
			}
		}
	}
	return groups
}

// directionTreeAtLocked schedules the current result's deadline in place of the previous result's (b.mu held).
func (s *Service) directionTreeAtLocked(at time.Time) {
	b := &s.dtree
	if b.wake.Equal(at) || s.runCtx().Err() != nil {
		return
	}
	if b.wakeTimer != nil {
		b.wakeTimer.Stop()
	}
	b.wake, b.wakeTimer = at, nil
	if at.IsZero() {
		return
	}
	fire := func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if !b.wake.Equal(at) {
			return
		}
		b.wake, b.wakeTimer = time.Time{}, nil
		s.directionTreeScheduleLocked()
	}
	if b.after != nil {
		b.after(time.Until(at), fire)
		return
	}
	b.wakeTimer = time.AfterFunc(time.Until(at), fire)
}

// directionTreeParts builds the open tree. To-do attribution includes historical directions. directionOf restricts
// the tree's groups to current leaders.
func (s *Service) directionTreeParts(ctx context.Context, now time.Time) (*treeBuild, Settings, map[string]string) {
	saved, settingsOK := s.settingsLastGood(ctx)
	cfg := s.effective(ctx, saved)
	inactive, leadersErr := s.inactiveDirectionLeaders(ctx, cfg.Leaders)
	if len(inactive) > 0 {
		cfg.Leaders = slices.DeleteFunc(slices.Clone(cfg.Leaders), func(id string) bool { return slices.Contains(inactive, id) })
	}
	projects := s.directionProjects(ctx)
	projectNames, namesOK := s.projectNames(ctx, projects...)
	leads, names := s.currentLeadersNamed(ctx, cfg, projectNames, namesOK)
	all := s.directionTreeTodos()
	// Resolve attribution before a hot window drops history needed for umbrella inference.
	effectiveDirs := s.directionOwners(all).resolveEffectiveDirections(all, s.todoDirectionLabels(ctx, cfg))
	if cutoff := todolist.FromContext(ctx); !cutoff.IsZero() {
		all, _, _ = todolist.Select(all, cutoff, func(row listedTodo) todolist.Meta { return hotTodoMeta(&row.Todo) })
	}
	reviewErr := s.listDecisionReviews(ctx, all)
	if reviewErr != nil {
		s.logf("direction tree decision reviews: %v", reviewErr)
	}
	states, stateErr := s.readTodoDisplays(ctx, all, now)
	ctx = roundread.With(ctx)
	queueIDs := todoQueuedPlanIDs(all)
	s.populateTodoReadiness(ctx, all, states, false, queueIDs)
	s.populateTodoStartWaits(ctx, all, states, now, false, queueIDs)
	asks := s.todoAsks(ctx) // once the to-dos are let go: it reads them itself
	var undone []Todo
	wantCards := map[string]map[string]bool{}
	for i := range all {
		if a, ok := asks[all[i].ID]; ok {
			all[i].Ask = &a
		}
		if all[i].DoneAt == nil {
			undone = append(undone, all[i].Todo)
		}
		if all[i].DoneAt == nil || all[i].StartError != "" {
			linked := hasParkInteractionLink(all[i].Supervision)
			for _, a := range all[i].Agents {
				if a.ReleasedAt != nil && !linked || a.DismissedAt != nil {
					continue
				}
				m := s.canonical(a.MachineID)
				if wantCards[m] == nil {
					wantCards[m] = map[string]bool{}
				}
				wantCards[m][a.SessionID] = true
			}
		}
	}
	lists, reached := s.agentSessionLists(ctx, undone)
	cards := s.todoRunCards(wantCards)
	heldOnly := s.heldOnlySessions()
	loc := zoneOf(cfg.Timezone)
	tb := newTreeBuild(s, cfg.Main, leads, all, lists, cards, heldOnly, reached, now, loc, cfg, states)
	tb.result = directionTreeResult{projects: projects, names: projectNames, namesOK: namesOK,
		partial: !settingsOK || leadersErr != nil || reviewErr != nil || stateErr != nil}
	tb.effectiveDirs = effectiveDirs
	return tb, cfg, names
}

func (tb *treeBuild) noteTreeDeadline(at time.Time) {
	if at.After(tb.now) && (tb.result.until.IsZero() || at.Before(tb.result.until)) {
		tb.result.until = at
	}
}

func (tb *treeBuild) treeDeadlines() {
	for id, todo := range tb.todos {
		if todo.DoneAt != nil && todo.StartError == "" {
			continue
		}
		tb.noteTreeDeadline(tb.views[id].NextChangeAt)
		placed := tb.placed[id]
		if todo.blockerReadFailed || todo.DoneAt == nil && !tb.reached[id] && !tb.s.fleetOn() {
			tb.result.partial = true
		}
		if todo.DoneAt == nil {
			tb.noteTreeDeadline(placed.Last.Add(leaderTaskStuckAfter(todo.Todo)))
		}
		if park := todo.Supervision.parking(); park != nil {
			tb.noteTreeDeadline(park.Until)
			if park.Handoff == nil && !park.DueAt.IsZero() && park.DueResends >= maxParkedDueResends {
				tb.noteTreeDeadline(laterTime(park.DueAt, park.Until).Add(parkedDueResendAfter))
			}
		}
	}
	asks := &tb.s.askTodos
	asks.Lock()
	tb.result.partial = tb.result.partial || !asks.Loaded()
	for _, ask := range asks.List() {
		if !ask.ByDefault && ask.Held(tb.now) {
			tb.noteTreeDeadline(ask.ClaimedAt.Add(askround.ClaimHold))
		}
	}
	asks.Unlock()
	tb.s.accept.mu.Lock()
	tb.result.partial = tb.result.partial || !tb.s.accept.loaded
	tb.s.accept.mu.Unlock()
	tb.s.titles.mu.Lock()
	tb.result.partial = tb.result.partial || !tb.s.titles.loaded
	tb.s.titles.mu.Unlock()
}

func visitTreeAgents(agents []treeAgent, fn func(string) bool) bool {
	for _, a := range agents {
		if fn(a.SessionID) || visitTreeAgents(a.Children, fn) {
			return true
		}
	}
	return false
}

func visitTreeRows(rows []treeDirection, hiddenTasks map[string]bool, fn func(string) bool) bool {
	for _, row := range rows {
		if fn(row.ID) {
			return true
		}
		for _, task := range row.Tasks {
			if hiddenTasks[task.ID] || visitTreeAgents(task.Agents, fn) {
				return true
			}
		}
		for _, sess := range row.Sessions {
			if fn(sess.SessionID) {
				return true
			}
		}
	}
	return false
}

// directionTreeTodos returns the open/failed to-dos and the closed closure that can affect their tree placement.
func (s *Service) directionTreeTodos() []listedTodo {
	s.todos.mu.RLock()
	curGen := s.todos.gen.Load()
	if curGen == 0 {
		s.todos.mu.RUnlock()
		return s.treeTodos()
	}
	snap := s.todos.indexCache.SnapshotLocked(curGen, s.buildTodoIndexSnapshotLocked)
	selected := fleetinventory.ExpandDirectionTreeIDs(snap.OpenOrFailedIDs(), func(id string, add func(string)) {
		t := s.todos.todos[id]
		if t == nil {
			return
		}
		if t.PartOf != "" && s.todos.todos[t.PartOf] != nil {
			add(t.PartOf)
		}
		for child := range s.todos.childrenByTodo[id] {
			add(child)
		}
		if t.Supervision != nil {
			if m, sid, ok := parseLeaderRef(t.Supervision.Supervisor); ok {
				for _, lid := range snap.LeaderTodos(s.canonical(m), sid) {
					add(lid)
				}
			}
		}
		if t.StartError != "" && !t.Cancelled() {
			s.todos.collectRelatedLocked(t, func(rel *Todo) { add(rel.ID) })
		}
		if hasParkInteractionLink(t.Supervision) {
			for _, a := range t.Agents {
				if a.DismissedAt == nil && a.StartError == "" {
					for _, oid := range snap.ClosedTodosForSession(a.SessionID) {
						add(oid)
					}
				}
			}
		}
	})
	return s.copyTreeTodosLocked(selected)
}

// treeTodos are every to-do as the tree reads them, by id.
func (s *Service) treeTodos() []listedTodo {
	s.todos.mu.RLock()
	return s.copyTreeTodosLocked(nil)
}

func (s *Service) copyTreeTodosLocked(selected map[string]bool) []listedTodo {
	n := len(s.todos.todos)
	if selected != nil {
		n = len(selected)
	}
	all := make([]listedTodo, 0, n)
	add := func(t *Todo) {
		if t == nil {
			return
		}
		raw := copyTodoLocked(t)
		shown := formatOwnedTodo(raw)
		shown.DoneBy = raw.DoneBy
		all = append(all, listedTodo{Todo: shown})
	}
	if selected == nil {
		for _, t := range s.todos.todos {
			add(t)
		}
	} else {
		for id := range selected {
			add(s.todos.todos[id])
		}
	}
	s.todos.mu.RUnlock()
	slices.SortFunc(all, func(a, b listedTodo) int { return cmp.Compare(a.ID, b.ID) })
	return all
}

func hotTodoMeta(t *Todo) todolist.Meta {
	m := todolist.NewMeta(t.ID, !t.closedForGood(), t.DoneAt, t.After)
	parent := func(id string) {
		if id != "" {
			m.AddParent(id)
		}
	}
	parent(t.PartOf)
	parent(t.SplitFrom)
	parent(t.MergedInto)
	parent(t.CoveredBy)
	if sup := t.Supervision; sup != nil {
		if _, session, ok := parseLeaderRef(sup.Supervisor); ok {
			m.RequireLeader(session)
		} else {
			parent(sup.Supervisor)
		}
	}
	for _, agent := range t.Agents {
		parent(agent.Via)
		if agent.Source == sourceLeader && agent.SessionID != "" {
			m.ProvideLeader(agent.SessionID)
		}
	}
	return m
}

// directionOwners indexes the to-dos and their task-leader Agents for attribution. It asks no computer.
func (s *Service) directionOwners(all []listedTodo) *treeBuild {
	tb := &treeBuild{s: s, todos: map[string]listedTodo{}, leaderAgent: map[[2]string][]string{}}
	for _, t := range all {
		tb.index(t)
	}
	return tb
}

// treeBuild is one build of the tree: the to-dos placed, the sessions by machine and id, and what is nested where.
type treeBuild struct {
	s             *Service
	main          string
	leads         []string
	effectiveDirs map[string]string // effective direction ID by to-do ID
	todos         map[string]listedTodo
	placed        map[string]todoTriage
	views         map[string]assistantwire.TodoSummary
	waits         map[string]*assistantwire.TodoWait
	reviewing     map[string]bool    // pending review in the To-dos board projection
	carried       map[string]bool    // open PartOf steps already rolled up onto an open top-level parent
	heldOnly      map[[2]string]bool // canonical (machine, session) waiting only on Delegating cards
	open          []string           // the ids the To-dos page counts open, by id
	reached       map[string]bool
	now           time.Time
	result        directionTreeResult

	sessions map[[2]string]proto.Session
	lists    map[string][]proto.Session    // the complete lists read once for this build, by machine
	listed   map[string]bool               // computers whose complete current list was read during this build
	codexKid map[[2]string][]proto.Session // a machine's Codex sub-agent sessions still going, by parent session
	// leaderAgent: every task leader's Agent (machine, session) and the to-dos it is the leader Agent of.
	leaderAgent map[[2]string][]string
	// workerAt: an open worker task listed under a leader Agent instead of on its own: the leader task and that Agent.
	workerAt map[string]treeAttach
	// workersUnder: the worker tasks under each (leader task, leader Agent).
	workersUnder map[treeAttach][]string
}

// index adds to-do t, and the leader Agents it has.
func (tb *treeBuild) index(t listedTodo) {
	tb.todos[t.ID] = t
	for _, a := range t.Agents {
		if a.Source == sourceLeader {
			k := [2]string{a.MachineID, a.SessionID}
			tb.leaderAgent[k] = append(tb.leaderAgent[k], t.ID)
		}
	}
}

type treeAttach struct {
	task  string
	agent [2]string
}

func newTreeBuild(s *Service, main string, leads []string, all []listedTodo, lists map[string][]proto.Session,
	cards map[[2]string][]proto.Interaction, heldOnly map[[2]string]bool, reached map[string]bool, now time.Time, loc *time.Location, cfg Settings, states map[string]assistantwire.TodoDisplayState) *treeBuild {
	tb := &treeBuild{s: s, main: main, leads: leads, todos: map[string]listedTodo{}, views: map[string]assistantwire.TodoSummary{},
		waits: map[string]*assistantwire.TodoWait{}, carried: map[string]bool{}, heldOnly: heldOnly, reached: reached, now: now,
		sessions: map[[2]string]proto.Session{}, lists: lists, listed: map[string]bool{}, codexKid: map[[2]string][]proto.Session{},
		leaderAgent: map[[2]string][]string{}, workerAt: map[string]treeAttach{}, workersUnder: map[treeAttach][]string{}}
	for machine, list := range lists {
		tb.listed[machine] = true
		for _, c := range list {
			c.MachineID = machine
			tb.sessions[[2]string{machine, c.SessionID}] = c
			if c.ParentSessionID != "" && treeGoing(c) {
				k := [2]string{machine, c.ParentSessionID}
				tb.codexKid[k] = append(tb.codexKid[k], c)
			}
		}
	}
	for k := range tb.codexKid {
		slices.SortFunc(tb.codexKid[k], func(a, b proto.Session) int { return cmp.Compare(a.SessionID, b.SessionID) })
	}
	look := func(machine, id string) (proto.Session, bool) {
		c, ok := tb.sessions[[2]string{machine, id}]
		return c, ok
	}
	facts := make([]projection.Facts, len(all))
	for i := range all {
		f := projectionFacts(all[i], tb.sessions, loc)
		applyTodoProjectionSettings(&f, cfg)
		if canonical, ok := states[f.ID]; ok {
			f.Canonical = &canonical
		}
		if all[i].DoneAt == nil || all[i].StartError != "" {
			f.Unreached = !reached[all[i].ID]
			linked := hasParkInteractionLink(all[i].Supervision)
			for _, a := range all[i].Agents {
				if a.ReleasedAt != nil && !linked || a.DismissedAt != nil {
					continue
				}
				f.Interactions = append(f.Interactions, cards[[2]string{s.canonical(a.MachineID), a.SessionID}]...)
			}
		}
		facts[i] = f
	}
	projection.VisitRows(facts, now, func(i int, v assistantwire.TodoSummary, wait *assistantwire.TodoWait, section string, _ assistantwire.TodoBlockerID) {
		tb.views[all[i].ID] = v
		if wait != nil {
			tb.waits[all[i].ID] = wait
		}
		if section == string(assistantwire.TodoBoardSectionKeyPendingReview) {
			if tb.reviewing == nil {
				tb.reviewing = make(map[string]bool)
			}
			tb.reviewing[all[i].ID] = true
		}
	})
	tb.placed = make(map[string]todoTriage, len(all))
	for _, t := range all {
		v := tb.views[t.ID]
		tb.index(t)
		tb.placed[t.ID] = todoTriageFromProjectionView(t, v, look)
		if projectionViewCountsAsOpen(v) {
			tb.open = append(tb.open, t.ID)
		}
	}
	for _, id := range tb.open {
		if at, ok := tb.leaderOf(tb.todos[id].Todo); ok {
			tb.workerAt[id] = at
		}
	}
	// List tasks in leader cycles on their own deterministically; tasks leading into a cycle stay nested.
	var loop []string
	for _, id := range tb.open {
		seen := map[string]bool{}
		for at, ok := tb.workerAt[id]; ok && !seen[at.task]; at, ok = tb.workerAt[at.task] {
			if at.task == id {
				loop = append(loop, id)
				break
			}
			seen[at.task] = true
		}
	}
	for _, id := range loop {
		delete(tb.workerAt, id)
	}
	for _, id := range tb.open {
		if at, ok := tb.workerAt[id]; ok {
			tb.workersUnder[at] = append(tb.workersUnder[at], id)
		}
	}
	// Match projection.Counts step roll-up: when a top-level open parent carries a PartOf step, projection.Views rolls
	// the step's NeedsYou onto the parent, so the step must not be double-counted in needs_you.
	topOpen := map[string]bool{}
	for _, id := range tb.open {
		if _, nested := tb.workerAt[id]; !nested && tb.views[id].Phase != assistantwire.TodoPhaseDone {
			topOpen[id] = true
		}
	}
	for _, id := range tb.open {
		t := tb.todos[id]
		if todoCarriedByParent(t.Todo, topOpen[t.PartOf]) {
			tb.carried[t.ID] = true
		}
	}
	return tb
}

// treeGoing: a Codex sub-agent session not finished (working, or waiting for the owner).
func treeGoing(c proto.Session) bool {
	st := triageStateOf(c)
	return st == proto.StateWorking || st == proto.StateNeedsYou
}

func (tb *treeBuild) isOpen(id string) bool {
	_, ok := slices.BinarySearch(tb.open, id)
	return ok
}

// leaderOf returns the open leader task and active leader Agent that nests worker t, if any.
func (tb *treeBuild) leaderOf(t Todo) (treeAttach, bool) {
	if t.Supervision == nil {
		return treeAttach{}, false
	}
	machine, sid, ok := parseLeaderRef(t.Supervision.Supervisor)
	if !ok {
		return treeAttach{}, false
	}
	k := [2]string{tb.s.canonical(machine), sid}
	for _, id := range tb.leaderAgent[k] {
		if id != t.ID && tb.isOpen(id) && treeActiveLeader(tb.todos[id].Todo, k) {
			return treeAttach{task: id, agent: k}, true
		}
	}
	var best TodoAgent
	var at treeAttach
	found := false
	for _, a := range t.Agents {
		if a.Source != sourceWorker || a.Via == "" || a.Via == t.ID || !tb.isOpen(a.Via) {
			continue
		}
		for _, l := range tb.todos[a.Via].Agents {
			if l.Source == sourceLeader && l.active() && (!found || l.LinkedAt.After(best.LinkedAt)) {
				best, found = l, true
				at = treeAttach{task: a.Via, agent: [2]string{l.MachineID, l.SessionID}}
			}
		}
	}
	return at, found
}

// treeActiveLeader: k is an active leader Agent of t.
func treeActiveLeader(t Todo, k [2]string) bool {
	return slices.ContainsFunc(t.Agents, func(a TodoAgent) bool {
		return a.Source == sourceLeader && a.active() && a.MachineID == k[0] && a.SessionID == k[1]
	})
}

// taskOwner is t's supervisor, or its task leader's own supervisor for a worker listed on its own.
func (tb *treeBuild) taskOwner(t Todo) string {
	if t.Supervision == nil {
		return ""
	}
	sup := t.Supervision.Supervisor
	if machine, sid, ok := parseLeaderRef(sup); ok {
		sup = ""
		// Todo reads use different row orders. The lowest ID gives the same owner in each read.
		best := ""
		for _, id := range tb.leaderAgent[[2]string{tb.s.canonical(machine), sid}] {
			if l := tb.todos[id].Todo; l.Supervision != nil && (best == "" || id < best) {
				if _, _, ref := parseLeaderRef(l.Supervision.Supervisor); !ref {
					best, sup = id, l.Supervision.Supervisor
				}
			}
		}
	}
	return sup
}

// directionOf places open work under a current leader or under the secretary.
func (tb *treeBuild) directionOf(t Todo) string {
	if id := tb.effectiveDirs[t.ID]; id != "" && slices.Contains(tb.leads, id) {
		return id
	}
	return ""
}

// isUserCheck: an open task accepted by its supervisor awaiting optional owner verification (not blocking Needs you).
func isUserCheck(t listedTodo) bool {
	return t.DoneAt == nil && triageReviewState(t.Todo) == reviewUserCheck
}

// taskWaiting reports whether an open non-running task is waiting externally, matching todo/projection.
func (tb *treeBuild) taskWaiting(t listedTodo, v assistantwire.TodoSummary, hasView, running bool) bool {
	if running {
		return false
	}
	if hasView {
		if v.Phase == assistantwire.TodoPhaseWorking || v.Section == assistantwire.TodoListSectionWorking {
			return false
		}
		if v.Phase == assistantwire.TodoPhaseWaiting || v.Section == assistantwire.TodoListSectionWaiting {
			return true
		}
	}
	if tb.waits[t.ID] != nil {
		return true
	}
	return t.Supervision.state(t.Todo) == reviewParked
}

// state returns listed task t's tree state (first match wins), following todo/projection for needs_you while
// keeping user_check in review with counts.user_check.
func (tb *treeBuild) state(t listedTodo) string {
	return tb.stateWithRunning(t, treeRunning(tb.agents(t.ID, map[[2]string]bool{})))
}

func (tb *treeBuild) stateWithRunning(t listedTodo, running bool) string {
	tr := tb.placed[t.ID]
	v, hasView := tb.views[t.ID]
	needsYou := tr.Section == triageWaiting
	if hasView {
		needsYou = projectionViewNeedsYou(v, t.Quiet) && !tb.carried[t.ID]
	}
	ask := triageOpenAsk(t.Ask)
	verifyAsk := ask != nil && (ask.Outcome == "" || ask.Outcome == outcomeDone)
	switch {
	case needsYou:
		return treeNeedsYou
	case isUserCheck(t):
		return treeReview
	case v.Reason == assistantwire.TodoReasonQueued:
		return treePlanned
	// The board's review bucket can still project to Working for older To-dos clients during its quiet window.
	case tb.reviewing[t.ID] || (v.Section == assistantwire.TodoListSectionJustFinished || tr.Section != triageWorking) &&
		(t.Supervision.state(t.Todo) == reviewPending || verifyAsk):
		return treeReview
	case notStarted(t.Todo) && !(hasView && v.Section == assistantwire.TodoListSectionWorking) && !tb.taskWaiting(t, v, hasView, running):
		return treePlanned
	case taskStuck(t.Todo, tr, tb.reached[t.ID], tb.now):
		return treeStuck
	case tb.taskWaiting(t, v, hasView, running):
		return treeWaiting
	}
	return treeWorking
}

// tree is the directions in order with the secretary group last, followed by the separate conversation groups.
func (tb *treeBuild) tree(names, conversations map[string]string) directionTree {
	groups := make(map[string]*treeDirection, len(tb.leads)+1)
	chats := make(map[string]*treeDirection, len(conversations))
	out := directionTree{Directions: make([]treeDirection, 0, len(tb.leads)+1)}
	for _, id := range tb.leads {
		groups[id] = &treeDirection{ID: id, Name: names[id], Tasks: []treeTask{}}
	}
	for id, name := range conversations {
		chats[id] = &treeDirection{ID: id, Name: name, Tasks: []treeTask{}}
	}
	sec := &treeDirection{ID: tb.main, Secretary: true, Tasks: []treeTask{}}
	for _, id := range tb.open {
		if _, nested := tb.workerAt[id]; nested {
			continue
		}
		t := tb.todos[id]
		g := sec
		if lead := tb.directionOf(t.Todo); lead != "" {
			g = groups[lead]
		} else if origin := cmp.Or(t.ConversationID, t.Origin); chats[origin] != nil && tb.taskKeepsConversation(t.Todo, origin) {
			g = chats[origin]
		}
		agents := tb.agents(t.ID, map[[2]string]bool{})
		running := treeRunning(agents)
		state := tb.stateWithRunning(t, running)
		supervisionstore.AddTreeCount(&g.Counts, state)
		if state == treeReview && isUserCheck(t) {
			g.Counts.UserCheck++
		}
		g.Running = g.Running || running
		var reason assistantwire.TodoReason
		if state == treePlanned && tb.views[id].Reason == assistantwire.TodoReasonQueued {
			reason = assistantwire.TodoReasonQueued
		}
		var waitKind assistantwire.TodoWaitKind
		if state == treeWaiting {
			if w := tb.waits[id]; w != nil && w.Kind.Valid() {
				waitKind = w.Kind
			} else if t.Supervision.state(t.Todo) == reviewParked {
				waitKind = assistantwire.TodoWaitKindParked
			}
		}
		g.Tasks = append(g.Tasks, treeTask{ID: t.ID, Title: t.Title, State: state, Reason: reason, WaitKind: waitKind, Agents: agents,
			Responsible: todolist.CloneResponsible(t.Responsible), last: tb.placed[id].Last})
	}
	for _, g := range append(supervisionstore.OrderedGroups(groups, tb.leads), sec) {
		g.sortTasks()
		out.Directions = append(out.Directions, *g)
	}
	for _, id := range slices.Sorted(maps.Keys(chats)) {
		g := chats[id]
		g.sortTasks()
		out.Conversations = append(out.Conversations, *g)
	}
	return out
}

func (tb *treeBuild) taskKeepsConversation(t Todo, origin string) bool {
	// Ending a direction hands its existing work back to main. A new task from the same chat can still live there.
	for _, id := range [...]string{origin, t.Origin, tb.effectiveDirs[t.ID]} {
		if id == "" || id == tb.main || slices.Contains(tb.leads, id) {
			continue
		}
		if d := tb.s.directionOf(id); d != nil && (d.EndedAt == nil || !t.CreatedAt.After(*d.EndedAt)) {
			return false
		}
	}
	return true
}

func (d *treeDirection) sortTasks() {
	slices.SortStableFunc(d.Tasks, func(a, b treeTask) int {
		return cmp.Or(cmp.Compare(slices.Index(treeStates, a.State), slices.Index(treeStates, b.State)),
			b.last.Compare(a.last), cmp.Compare(a.ID, b.ID))
	})
}

func (d *treeDirection) setSessions(sessions []directionSession) {
	d.Sessions = sessions
	d.Running = d.Running || slices.ContainsFunc(sessions, func(s directionSession) bool { return s.State == proto.StateWorking })
}

// treeRunning: one of these Agents, or one under them, is at work (its session working as its row shows it).
func treeRunning(agents []treeAgent) bool {
	return slices.ContainsFunc(agents, func(a treeAgent) bool { return a.State == proto.StateWorking || treeRunning(a.Children) })
}

// agents are task id's active Agents as nodes: one spawned by another Agent of the task under it, the rest at the top
// (in the order the task has them); seen keeps each Agent to one place in the task's subtree.
func (tb *treeBuild) agents(id string, seen map[[2]string]bool) []treeAgent {
	t := tb.todos[id].Todo
	var active []TodoAgent
	mine := map[[2]string]bool{}
	for _, a := range t.Agents {
		if a.active() {
			active = append(active, a)
			mine[[2]string{a.MachineID, a.SessionID}] = true
		}
	}
	under := func(a TodoAgent) ([2]string, bool) { // the Agent of this task that spawned a
		if a.Source != sourceSpawned {
			return [2]string{}, false
		}
		m, sid, ok := parseLeaderRef(a.Via)
		k := [2]string{tb.s.canonical(m), sid}
		return k, ok && mine[k] && k != [2]string{a.MachineID, a.SessionID}
	}
	var node func(a TodoAgent) treeAgent
	node = func(a TodoAgent) treeAgent {
		k := [2]string{a.MachineID, a.SessionID}
		seen[k] = true
		n := tb.sessionNode(a.MachineID, a.SessionID, a.Title, a.Agent)
		var kids []treeAgent
		for _, c := range active {
			if p, ok := under(c); ok && p == k && !seen[[2]string{c.MachineID, c.SessionID}] {
				kids = append(kids, node(c))
			}
		}
		for _, w := range tb.workersUnder[treeAttach{task: id, agent: k}] {
			kids = append(kids, tb.agents(w, seen)...)
		}
		n.Children = append(kids, tb.sessionKids(a.MachineID, a.SessionID, a.Agent, seen)...)
		return n
	}
	out := []treeAgent{}
	for _, a := range active {
		if _, ok := under(a); !ok && !seen[[2]string{a.MachineID, a.SessionID}] {
			out = append(out, node(a))
		}
	}
	for _, a := range active { // spawned by one another in a loop: at the top, so none is lost
		if !seen[[2]string{a.MachineID, a.SessionID}] {
			out = append(out, node(a))
		}
	}
	return out
}

// sessionNode is the node of session machine/id: its title and state as the apps get them (title the to-do's own
// when the session has none or was not found). A session whose pending cards are all held by a supervisor is working,
// not waiting on the user.
func (tb *treeBuild) sessionNode(machine, id, title, agent string) treeAgent {
	n := treeAgent{MachineID: machine, SessionID: id, Title: title, Agent: agent}
	if c, ok := tb.sessions[[2]string{machine, id}]; ok {
		st := triageStateOf(c)
		if st == proto.StateNeedsYou && tb.heldOnly[[2]string{tb.s.canonical(machine), id}] {
			st = proto.StateWorking
		}
		n.Title, n.Agent, n.State = cmp.Or(c.Title, title), cmp.Or(agent, c.Agent), st
	}
	return n
}

// sessionKids are the Agents under session machine/id that are not to-do Agents: its reported in-session sub-agents
// (nested by the sub-agent that launched each) and its Codex sub-agent sessions still going.
func (tb *treeBuild) sessionKids(machine, id, agent string, seen map[[2]string]bool) []treeAgent {
	var out []treeAgent
	if c, ok := tb.sessions[[2]string{machine, id}]; ok {
		reported := map[string]bool{}
		byParent := map[string][]int{}
		for i, a := range c.Subagents {
			reported[a.ID] = true
			byParent[a.ParentID] = append(byParent[a.ParentID], i)
		}
		var appendNode func([]treeAgent, proto.Subagent) []treeAgent
		appendNode = func(nodes []treeAgent, a proto.Subagent) []treeAgent {
			sid := cmp.Or(a.SessionID, id+"@"+a.ID)
			key := [2]string{machine, sid}
			if seen[key] {
				return nodes
			}
			seen[key] = true
			n := treeAgent{MachineID: machine, SessionID: sid, Title: cmp.Or(a.Description, a.Type),
				Agent: cmp.Or(agent, c.Agent), State: cond(a.Running, proto.StateWorking, proto.StateIdle)}
			for _, i := range byParent[a.ID] {
				n.Children = appendNode(n.Children, c.Subagents[i])
			}
			return append(nodes, n)
		}
		for _, a := range c.Subagents {
			if a.ParentID == "" || a.ParentID == a.ID || !reported[a.ParentID] {
				out = appendNode(out, a)
			}
		}
		for _, a := range c.Subagents { // launched by one another in a loop: at the top, so none is lost
			out = appendNode(out, a)
		}
	}
	for _, kid := range tb.codexKid[[2]string{machine, id}] {
		k := [2]string{machine, kid.SessionID}
		if seen[k] {
			continue
		}
		seen[k] = true
		n := tb.sessionNode(machine, kid.SessionID, "", kid.Agent)
		n.Children = tb.sessionKids(machine, kid.SessionID, kid.Agent, seen)
		out = append(out, n)
	}
	return out
}
