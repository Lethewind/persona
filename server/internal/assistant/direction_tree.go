package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/sidebar"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/workspace"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/roundread"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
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
type directionTree = sidebar.DirectionTree

// treeDirection is one direction, an ordinary conversation, or the secretary group.
type treeDirection = sidebar.TreeDirection

type treeDeferredTask = sidebar.DeferredTask

type treeCounts = wire.SupervisorProjectionCounts

type treeTask = sidebar.TreeTask

type treeAgent = sidebar.TreeAgent

type directionSession = sidebar.DirectionSession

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
	sessions      map[string][]directionSession
	machines      map[string]bool
	sessionFilter sidebar.SessionChangeFilter
	flight        todolist.InFlight[string, *directionTreeResult]
	hotFlight     todolist.InFlight[string, []byte]
}

type directionTreeResult struct {
	gen        uint64
	body       []byte
	legacy     []byte
	etag       string
	legacyETag string
	digest     [sha256.Size]byte
	until      time.Time
	computers  map[string]directionComputer
	projects   []string
	names      map[string]string
	namesOK    bool
	partial    bool
	sessions   map[string][]directionSession
	machines   map[string]bool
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
			convHomes := !scoped && r.URL.Query().Get("conversation_homes") == "1"
			if hot && !scoped {
				key := r.URL.Query().Get("closed_window") + "|" + r.URL.Query().Get("conversation_homes")
				todolist.ServeJSONFlight(w, r, &s.dtree.hotFlight, key, func(flightCtx context.Context) (any, error) {
					tree := s.directionTree(flightCtx, now)
					if !convHomes {
						return tree.LegacyProjection(), nil
					}
					return tree, nil
				})
				return
			}
			tree := s.directionTree(ctx, now)
			if convHomes {
				apierr.WriteJSON(w, tree)
			} else {
				apierr.WriteJSON(w, tree.LegacyProjection())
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
		body, tag := result.legacy, result.legacyETag
		if r.URL.Query().Get("conversation_homes") == "1" {
			body, tag = result.body, result.etag
		}
		sidebar.WriteDirectionTree(w, r, body, tag)
	})
}

// directionTreeSoon schedules a settled rebuild after snapshot, to-do, or session changes.
func (s *Service) directionTreeSoon() { s.refreshDirectionTree(true) }

func (s *Service) refreshDirectionTree(priority bool) {
	b := &s.dtree
	b.mu.Lock()
	b.gen++
	fleetinventory.PrepareDirectionTreeSoonLocked(&b.mu, directionTreeSettle, &b.timer, b.armed, priority)
	s.directionTreeScheduleLocked()
	b.mu.Unlock()
	b.flight.Invalidate()
	b.hotFlight.Invalidate()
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
	fleetinventory.ArmDirectionTreeTimer(&b.mu, directionTreeSettle, s.store(), s.runCtx(), b.after, &b.runs,
		func(t *time.Timer) { b.timer = t }, func() { b.mu.Lock(); b.timer = nil; b.mu.Unlock() }, s.directionTreeSync)
}

// directionTreeSessions schedules a rebuild when machine d can affect an open task or direction session.
// directionTreeStop stops the tree's pending timers and waits for a comparison already running.
func (s *Service) directionTreeStop() {
	b := &s.dtree
	fleetinventory.StopDirectionTreeTimers(&b.mu, &b.mu, &b.timer, &b.armed, &b.runs, &b.wakeTimer, &b.wake)
	s.fleet.list.StopPublishing()
}

func (s *Service) directionTreeSessions(d DeviceSessions) {
	machine := s.canonical(d.MachineID)
	if s.dtree.sessionFilter.Changed(machine, d.Sessions) &&
		(s.todoRunsOn(d.MachineID) || s.directionSessionsOn(context.Background(), d.MachineID, d.Sessions)) &&
		fleetinventory.TreeSessionsChanged(&s.dtree.mu, machine, d.Sessions) {
		s.refreshDirectionTree(false)
	}
}

// directionSessionsOn reports whether machine may hold a session visible on the display tree.
func (s *Service) directionSessionsOn(ctx context.Context, machine string, list []proto.Session) bool {
	ctx = fleetinventory.BackgroundDeletionContext(ctx)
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
	ids := make([]string, len(list))
	for i := range list {
		ids[i] = list[i].SessionID
	}
	for _, origin := range s.origins().OfEach(ctx, ids) {
		if origin.Is(conversationhistory.OriginSpawned) && origin.Ref() != "" && origin.Ref() != cfg.BackgroundSupervisor {
			opened = append(opened, cmp.Or(origin.Machine(), cfg.MachineID))
		}
	}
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

func bgDeletionReadCtx(ctx context.Context) context.Context {
	return fleetinventory.DeletionReadContext(ctx)
}
func bgDeletionCacheTTL(ctx context.Context, base time.Duration) time.Duration {
	return fleetinventory.DeletionCacheTTL(ctx, base)
}
func cachedDeletedConversationsFor(s *Service, ctx context.Context, machine string, ids []string, far map[string]string) (map[string]deletedConversation, bool) {
	return fleetinventory.CachedDeletedByOrigin(ctx, s.deletedConversationsSnapshot, machine, ids, far, lookupRuntimeListID)
}

// directionTreeSync rebuilds and broadcasts {"type":"directions"} when the digest changes after to-dos load.
func (s *Service) directionTreeSync(ctx context.Context) {
	b := &s.dtree
	finish, ok := fleetinventory.BeginDirectionTreeSync(&b.mu, &b.armed, &b.busy, &b.pending, s.directionTreeScheduleLocked)
	if !ok {
		return
	}
	defer finish()
	if !s.todosLoaded() {
		return
	}
	result := s.directionTreeRead(ctx)
	if result == nil {
		return
	}
	fleetinventory.DirectionTreeSyncDone(ctx, &b.mu)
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
	res, _, err := b.flight.Do(ctx, "default", func(flightCtx context.Context) (*directionTreeResult, error) {
		return s.directionTreeReadUncoalesced(flightCtx), nil
	})
	if err != nil {
		return nil
	}
	return res
}

func (s *Service) directionTreeReadUncoalesced(ctx context.Context) *directionTreeResult {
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
		if stale && attempt+1 < fleetinventory.DirectionTreeMaxBuilds(ctx, directionTreeMaxBuilds) {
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
				if fleetinventory.BGThrottleEnabled() {
					s.directionTreeAtLocked(result.until)
				}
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
	body, legacy, digest, sessions, machines, complete, ok := sidebar.BuildDirectionTree(
		tree, tree.LegacyProjection(), slices.Concat(tree.Directions, tree.Conversations),
		func(d treeDirection) (string, bool, []directionSession) { return d.ID, d.Secretary, d.Sessions },
		func(s directionSession) string { return s.MachineID },
		func(visit func(map[string]*directionowner.Direction)) bool {
			all, loaded := s.directions().All(ctx)
			records := make(map[string]*directionowner.Direction, len(all))
			for id, d := range all {
				records[id] = &d
			}
			visit(records)
			return loaded
		},
		func(d *directionowner.Direction) *assistantwire.LeaderProgressSnapshot { return d.Progress },
		tree.SpaceSupervisors,
		func(sp wire.SpaceSupervisorProjection) string { return sp.SpaceSlug + "/" + string(sp.ID) },
		func(visit func(map[string]assistantwire.LeaderProgressSnapshot)) bool {
			stuck, progress := s.directions().Reported(ctx)
			visit(progress)
			return stuck != nil // nil: the reports could not be read
		},
	)
	if !ok {
		return nil
	}
	result.gen, result.digest, result.body, result.legacy = gen, digest, body, legacy
	result.sessions, result.machines, result.partial = sessions, machines, result.partial || !complete
	if !result.partial {
		inst := s.revision.Instance()
		result.etag = sidebar.DirectionTreeETag(inst, gen, digest, true)
		result.legacyETag = sidebar.DirectionTreeETag(inst, gen, digest, false)
	}
	return &result
}

// currentLeaders are the current leaders (assistant.leaders without the main conversation) in Settings.Leaders order,
// and their names as GET /api/v1/assistant/leaders gives them.
func (s *Service) currentLeaders(ctx context.Context, cfg Settings) ([]string, map[string]string) {
	pnames, pok := s.projectNames(ctx, s.directions().Projects(ctx)...)
	return s.currentLeadersNamed(ctx, cfg, pnames, pok)
}

func (s *Service) currentLeadersNamed(ctx context.Context, cfg Settings, pnames map[string]string, pok bool) ([]string, map[string]string) {
	titles, _ := s.titles.Snapshot()
	ids := make([]string, 0, len(cfg.Leaders))
	names := make(map[string]string, len(cfg.Leaders))
	records, _ := s.directions().All(ctx)
	for _, id := range cfg.Leaders {
		if id == "" || id == cfg.Main {
			continue
		}
		if _, seen := names[id]; seen {
			continue
		}
		d := records[id] // none yet: the title is its name
		ids = append(ids, id)
		names[id] = d.ShownName(titles[id].Title(), pnames, pok)
	}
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
	origins, originErr := s.directionOrigins(ctx)
	// Extension reads retain their existing projection. Ordinary conversation titles and sessions belong to the owner tree.
	_, scoped := ctx.Value(extensionReaderKey{}).(extensionGrant)
	var conversations map[string]string
	if rulesErr == nil && !scoped {
		conversations = tb.treeConversationNames(ctx, cfg, origins, look)
	}
	out := tb.tree(names, conversations)
	for i := range out.Directions {
		if d := s.directions().Of(out.Directions[i].ID); d != nil && d.Outside != nil {
			out.Directions[i].External = true
			out.Directions[i].MachineID = d.Outside.MachineID
			out.Directions[i].SessionID = d.Outside.SessionID
		}
	}
	if ctx.Err() != nil {
		return directionTree{}, directionTreeResult{}
	}
	var groups map[string][]directionSession
	err := errors.Join(rulesErr, originErr)
	if err == nil {
		groups, err = tb.directionSessionGroups(ctx, rules, origins, conversations, !scoped, look)
	}
	if ctx.Err() != nil {
		return directionTree{}, directionTreeResult{}
	}
	if err != nil {
		// Keep last-known direction sessions when placement could not be read, minus current task followers.
		s.logf("direction sessions: %v", err)
		groups = tb.directionLastSessions(s.todos.taskFollowers(s.canonical))
		tb.result.partial = true
	}
	for id, rows := range groups {
		groups[id] = s.taskVisibility().Directions(ctx, rows)
	}
	tb.directionTreeSessionRows(groups, out)
	for i := range out.Directions {
		d := &out.Directions[i]
		if !scoped || !d.Secretary {
			d.SetSessions(groups[d.ID])
		}
	}
	for i := range out.Conversations {
		d := &out.Conversations[i]
		d.SetSessions(groups[d.ID])
	}
	out.Conversations = slices.DeleteFunc(out.Conversations, func(d treeDirection) bool { return len(d.Tasks) == 0 && len(d.Sessions) == 0 && len(d.Deferred) == 0 })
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
				p, ok := s.directions().SpaceProgress(ctx, key)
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
	addPrivacyID := func(id string) bool { privacyIDs = append(privacyIDs, id); return false }
	sidebar.VisitTreeRows(out.Directions, nil, addPrivacyID)
	sidebar.VisitTreeRows(out.Conversations, nil, addPrivacyID)
	if snap := s.todos.sessionIndex(); snap.HasClosedAgentIndex() {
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
		sidebar.VisitTreeRows(out.Directions, nil, noteSess)
		sidebar.VisitTreeRows(out.Conversations, nil, noteSess)
		if len(closedIDs) > 0 {
			for _, cp := range s.todos.closedDirectionRows(snap, closedIDs, s.canonical) {
				cid := cp.ID
				privacyIDs = append(privacyIDs, fleetinventory.TaskPrivacyIDs(cp.Origin, cp.ConversationID, cp.Agents, func(a TodoAgent) string { return a.SessionID })...)
				if _, inTree := tb.todos[cid]; !inTree {
					tb.index(listedTodo{Todo: cp})
				}
			}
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
	if sidebar.VisitTreeRows(out.Directions, hiddenTasks, hidden) {
		out.Directions, redactErr = supervisionstore.RedactLegacyGroups(out.Directions, hiddenTasks, hidden, userCheck)
		redacted = true
	}
	if redactErr == nil && sidebar.VisitTreeRows(out.Conversations, hiddenTasks, hidden) {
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
					rows[i].Tasks[j].Last = tb.placed[rows[i].Tasks[j].ID].Last
				}
				for j := range rows[i].Deferred {
					rows[i].Deferred[j].Last = tb.placed[rows[i].Deferred[j].ID].Last
				}
			}
		}
	}
	out.Conversations = slices.DeleteFunc(out.Conversations, func(d treeDirection) bool { return len(d.Tasks) == 0 && len(d.Sessions) == 0 && len(d.Deferred) == 0 })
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
		fleetinventory.PromoteDirectionTreeLocked(&b.mu, directionTreeSettle, &b.timer, b.armed)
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
	projects := s.directions().Projects(ctx)
	projectNames, namesOK := s.projectNames(ctx, projects...)
	leads, names := s.currentLeadersNamed(ctx, cfg, projectNames, namesOK)
	all := s.directionTreeTodos()
	// Resolve attribution before a hot window drops history needed for umbrella inference.
	effectiveDirs := s.directionOwners(all, true).resolveEffectiveDirections(all, s.todoDirectionLabels(ctx, cfg))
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
	startErr := s.populateTodoStartWaits(ctx, all, states, now, false, queueIDs)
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
	hydrateTodoFreshness(ctx, s.store(), all, map[string]bool{}, now)
	lists, reached := s.agentSessionLists(ctx, undone)
	cards := s.todoRunCards(wantCards)
	heldOnly := s.heldOnlySessions()
	loc := cfg.Zone.Location()
	tb, pipelineErr := newTreeBuild(ctx, s, cfg.Main, leads, all, lists, cards, heldOnly, reached, now, loc, cfg, states)
	if pipelineErr != nil {
		s.logf("direction tree role pipelines: %v", pipelineErr)
	}
	tb.result = directionTreeResult{projects: projects, names: projectNames, namesOK: namesOK,
		partial: !settingsOK || leadersErr != nil || reviewErr != nil || stateErr != nil || pipelineErr != nil || startErr != nil}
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
		tb.noteTreeDeadline(tb.attention[id].FreshnessNext())
		placed := tb.placed[id]
		if todo.blockerReadFailed || todo.DoneAt == nil && !tb.reached[id] && !tb.s.fleetOn() {
			tb.result.partial = true
		}
		if todo.DoneAt == nil {
			tb.noteTreeDeadline(placed.Last.Add(leaderTaskStuckAfter(todo.Todo)))
		}
		if park := todo.Supervision.Parking(); park != nil {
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
	tb.result.partial = tb.result.partial || !tb.s.accept.Loaded() || !tb.s.titles.Loaded()
}

// directionTreeTodos returns the open/failed to-dos and the closed closure that can affect their tree placement.
func (s *Service) directionTreeTodos() []listedTodo {
	return formatTreeTodos(s.todos.directionTreeRows(s.canonical))
}

func (b *todoBook) directionTreeRows(canonical func(string) string) []Todo {
	return resolvingAliases(canonical, func(aliases map[string]string) ([]Todo, []string) {
		b.mu.RLock()
		defer b.mu.RUnlock()
		gen := b.gen.Load()
		var snap fleetinventory.TodoIndexSnapshot
		if gen != 0 {
			snap = b.indexCache.SnapshotLocked(gen, func() fleetinventory.TodoIndexSnapshot {
				return todobook.TodoIndexSnapshot(b.todos)
			})
		}
		return todobook.DirectionTreeRows(b.todos, b.childrenByTodo, b.byWorkIdentity, b.closedByRelation, snap, gen != 0, aliases)
	})
}

// resolvingAliases calls read, which takes the book's lock itself, until it knows the canonical id of every machine it
// meets. They are resolved between the calls, never under the lock: that can read the store. What it returns was read
// in one lock section.
func resolvingAliases(canonical func(string) string, read func(aliases map[string]string) ([]Todo, []string)) []Todo {
	aliases := map[string]string{}
	for {
		rows, unresolved := read(aliases)
		if len(unresolved) == 0 {
			return rows
		}
		for _, machine := range unresolved {
			aliases[machine] = canonical(machine)
		}
	}
}

// treeTodos are every to-do as the tree reads them, by id.
func (s *Service) treeTodos() []listedTodo {
	return formatTreeTodos(s.todos.treeRows())
}

func (b *todoBook) treeRows() []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	rows, _ := todobook.DirectionTreeRows(b.todos, b.childrenByTodo, b.byWorkIdentity, b.closedByRelation, fleetinventory.TodoIndexSnapshot{}, false, nil)
	return rows
}

func formatTreeTodos(rows []Todo) []listedTodo {
	out := make([]listedTodo, 0, len(rows))
	for _, raw := range rows {
		shown := formatOwnedTodo(raw)
		shown.DoneBy = raw.DoneBy
		out = append(out, listedTodo{Todo: shown})
	}
	return out
}

func hotTodoMeta(t *Todo) todolist.Meta {
	m := todolist.NewMeta(t.ID, !t.ClosedForGood(), t.DoneAt, t.After)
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

// directionOwners indexes to-dos and their task-leader Agents for attribution. When leadersOnly is true,
// only rows carrying a sourceLeader agent are stored in todos (avoiding copying thousands of non-leader rows).
func (s *Service) directionOwners(all []listedTodo, leadersOnly ...bool) *treeBuild {
	sparse := len(leadersOnly) > 0 && leadersOnly[0]
	tb := &treeBuild{s: s, todos: map[string]listedTodo{}, leaderAgent: map[[2]string][]string{}}
	for i := range all {
		if !sparse || slices.ContainsFunc(all[i].Agents, func(a TodoAgent) bool { return a.Source == sourceLeader }) {
			tb.index(all[i])
		}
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
	reviewing     map[string]bool                        // pending review in the To-dos board projection
	carried       map[string]bool                        // open PartOf steps already rolled up onto an open top-level parent
	attention     map[string]taskview.DirectionAttention // canonical rows and pipeline-owned needs_you attention
	heldOnly      map[[2]string]bool                     // canonical (machine, session) waiting only on Delegating cards
	open          []string                               // the ids the To-dos page counts open, by id
	deferred      []string                               // the deferred (can wait) ids the tree lists, by id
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

func newTreeBuild(ctx context.Context, s *Service, main string, leads []string, all []listedTodo, lists map[string][]proto.Session,
	cards map[[2]string][]proto.Interaction, heldOnly map[[2]string]bool, reached map[string]bool, now time.Time, loc *time.Location, cfg Settings, states map[string]assistantwire.TodoDisplayState) (*treeBuild, error) {
	tb := &treeBuild{s: s, main: main, leads: leads, todos: map[string]listedTodo{}, views: map[string]assistantwire.TodoSummary{},
		waits: map[string]*assistantwire.TodoWait{}, carried: map[string]bool{}, heldOnly: heldOnly, reached: reached, now: now,
		sessions: map[[2]string]proto.Session{}, lists: lists, listed: map[string]bool{}, codexKid: map[[2]string][]proto.Session{},
		leaderAgent: map[[2]string][]string{}, workerAt: map[string]treeAttach{}, workersUnder: map[treeAttach][]string{}}
	for machine, list := range lists {
		tb.listed[machine] = true
		for _, c := range list {
			c = fleetinventory.TaskRow(s.agentDirs, machine, c)
			c.MachineID = machine
			tb.sessions[[2]string{machine, c.SessionID}] = c
			if c.ParentSessionID != "" && !c.Archived && !c.IsDeleted() && !s.agentPrefs().SessionHiddenByHubDeletion(machine, c) && treeGoing(c) {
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
		all[i].Agents = s.taskRunLinks(ctx, all[i].Agents)
		f := projectionFacts(all[i], tb.sessions, loc)
		f.StartInFlight = all[i].DoneAt == nil && !all[i].Cancelled() && s.taskStartInFlight(all[i].ID)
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
	// Hydrate role pipelines from the sessions and cards this build already read, rather than reading runs again.
	pipelineErr := s.projectRolePipelines(ctx, all, facts, todoRunInputs{sessions: tb.sessions, cards: cards}, nil, now)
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
	tb.attention = taskview.FoldDirectionAttention(tb.s.taskManagerID(), facts,
		func(i int) *assistantwire.RolePipelineSummary { return all[i].RolePipeline }, tb.views, tb.waits, now)
	tb.placed = make(map[string]todoTriage, len(all))
	for _, t := range all {
		v := tb.views[t.ID]
		tb.index(t)
		tb.placed[t.ID] = todoTriageFromProjectionView(t, v, look)
		if workspace.ViewCountsAsOpen(v) && (v.Reason != assistantwire.TodoReasonCanWait || tb.attention[t.ID].NeedsAttention()) {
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
	carry := func(id string) bool {
		t := tb.todos[id]
		childNeedsYou := tb.views[id].Section == assistantwire.TodoListSectionNeedsYou || tb.attention[id].PipelineNeedsYou()
		return workspace.ViewCarriedByParent(t.PartOf, t.ID, topOpen[t.PartOf], tb.attention[t.PartOf].Canonical(), childNeedsYou, isOutsideDecisionTodo(t.ID))
	}
	openIDs := make(map[string]bool, len(tb.open))
	for _, id := range tb.open {
		openIDs[id] = true
		if carry(id) {
			tb.carried[id] = true
		}
	}
	for id, t := range tb.todos {
		if openIDs[id] || tb.carried[id] || t.Quiet || t.DoneAt != nil || t.Cancelled() {
			continue
		}
		v, ok := tb.views[id]
		if !ok || !(v.CanWait || v.Reason == assistantwire.TodoReasonCanWait) {
			continue
		}
		if carry(id) {
			tb.carried[id] = true
			continue
		}
		tb.deferred = append(tb.deferred, id)
	}
	slices.Sort(tb.deferred)
	return tb, pipelineErr
}

// treeGoing: a Codex sub-agent session not finished (working, or waiting for the owner).
func treeGoing(c proto.Session) bool {
	st := todoruntime.ShownState(c)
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
		if id != t.ID && tb.isOpen(id) && !tb.agentHidden(k[0], k[1]) && slices.ContainsFunc(tb.todos[id].Agents, func(a TodoAgent) bool {
			return a.Source == sourceLeader && a.Active() && a.MachineID == k[0] && a.SessionID == k[1]
		}) {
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
			if l.Source == sourceLeader && l.Active() && !tb.agentHidden(l.MachineID, l.SessionID) && (!found || l.LinkedAt.After(best.LinkedAt)) {
				best, found = l, true
				at = treeAttach{task: a.Via, agent: [2]string{l.MachineID, l.SessionID}}
			}
		}
	}
	return at, found
}

func (tb *treeBuild) agentHidden(machine, sid string) bool {
	c, listed := tb.sessions[[2]string{machine, sid}]
	canon := tb.s.canonical(machine)
	_, archived := tb.s.agentArchives.snapshot.ArchivedAt(canon, sid)
	return sidebar.TreeAgentHidden(c, listed, archived, tb.s.agentPrefs().HubSessionHidden(canon, sid, c, listed))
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
	return t.DoneAt == nil && triageReviewState(t.Todo) == todobook.ReviewUserCheck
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
	return t.Supervision.StateOf(t.Todo) == todobook.ReviewParked
}

// state returns listed task t's tree state (first match wins), following todo/projection for needs_you while
// keeping user_check in review with counts.user_check.
func (tb *treeBuild) state(t listedTodo) string {
	return tb.stateWithRunning(t, sidebar.TreeRunning(tb.agents(t.ID, map[[2]string]bool{})))
}

func (tb *treeBuild) stateWithRunning(t listedTodo, running bool) string {
	tr := tb.placed[t.ID]
	v, hasView := tb.views[t.ID]
	att := tb.attention[t.ID]
	needsYou := tr.Section == triageWaiting
	if hasView {
		needsYou = (att.NeedsAttention() || !t.Quiet && att.PipelineNeedsYou()) && !tb.carried[t.ID]
	}
	ask := triageOpenAsk(t.Ask)
	verifyAsk := ask != nil && (ask.Outcome == "" || ask.Outcome == acceptance.OutcomeDone)
	switch {
	case needsYou:
		return treeNeedsYou
	case isUserCheck(t):
		return treeReview
	case v.Reason == assistantwire.TodoReasonQueued:
		return treePlanned
	// The board's review bucket can still project to Working for older To-dos clients during its quiet window.
	case tb.reviewing[t.ID] || (v.Section == assistantwire.TodoListSectionJustFinished || tr.Section != triageWorking) &&
		(t.Supervision.StateOf(t.Todo) == todobook.ReviewPending || verifyAsk):
		return treeReview
	case hasView && att.RecheckHidden() && !tb.carried[t.ID]:
		return cond(running, treeWorking, treeWaiting)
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
		groups[id] = &treeDirection{ID: id, Name: names[id], Tasks: []treeTask{}, Executing: proto.Bool(false)}
	}
	for id, name := range conversations {
		chats[id] = &treeDirection{ID: id, Name: name, Tasks: []treeTask{}, Executing: proto.Bool(false)}
	}
	sec := &treeDirection{ID: tb.main, Secretary: true, Tasks: []treeTask{}, Executing: proto.Bool(false)}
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
		running := sidebar.TreeRunning(agents)
		state := tb.stateWithRunning(t, running)
		supervisionstore.AddTreeCount(&g.Counts, state)
		if state == treeReview && isUserCheck(t) {
			g.Counts.UserCheck++
		}
		g.AddActivity(running, sidebar.TreeExecuting(agents))
		var reason assistantwire.TodoReason
		if state == treePlanned && tb.views[id].Reason == assistantwire.TodoReasonQueued {
			reason = assistantwire.TodoReasonQueued
		}
		var waitKind assistantwire.TodoWaitKind
		if state == treeWaiting {
			if w := tb.waits[id]; w != nil && w.Kind.Valid() {
				waitKind = w.Kind
			} else if t.Supervision.StateOf(t.Todo) == todobook.ReviewParked {
				waitKind = assistantwire.TodoWaitKindParked
			}
		}
		g.Tasks = append(g.Tasks, treeTask{ID: t.ID, Title: t.Title, State: state, Reason: reason, WaitKind: waitKind, Agents: agents,
			Responsible: todolist.CloneResponsible(t.Responsible), Last: tb.placed[id].Last})
	}
	// Open owner decisions held for the briefing (Can wait) stay listed and counted nowhere in Needs you (U8
	// listed-not-counted): the open pass above leaves them out, so count and list them per group here. tb.deferred
	// already excludes quiet, carried and open tasks; a task whose attention still alerts went through the open pass.
	deferred := map[*treeDirection][]treeDeferredTask{}
	for _, id := range tb.deferred {
		t := tb.todos[id]
		g := sec
		if lead := tb.directionOf(t.Todo); lead != "" {
			g = groups[lead]
		} else if origin := cmp.Or(t.ConversationID, t.Origin); chats[origin] != nil && tb.taskKeepsConversation(t.Todo, origin) {
			g = chats[origin]
		}
		if g == nil {
			continue
		}
		g.Counts.CanWait++
		deferred[g] = append(deferred[g], treeDeferredTask{ID: id, Title: t.Title, Last: tb.placed[id].Last})
	}
	for g, list := range deferred {
		g.Deferred = list
		g.SortDeferred()
	}
	for _, g := range append(supervisionstore.OrderedGroups(groups, tb.leads), sec) {
		g.SortTasks()
		out.Directions = append(out.Directions, *g)
	}
	for _, id := range slices.Sorted(maps.Keys(chats)) {
		g := chats[id]
		g.SortTasks()
		out.Conversations = append(out.Conversations, *g)
	}
	return out
}

func (tb *treeBuild) taskKeepsConversation(t Todo, origin string) bool {
	return convpins.TaskKeepsConversation(origin, t.Origin, tb.effectiveDirs[t.ID], tb.main, tb.taskOwner(t), tb.leads, t.CreatedAt, func(id string) (bool, *time.Time) {
		if d := tb.s.directions().Of(id); d != nil {
			return true, d.EndedAt
		}
		return false, nil
	})
}

// agents are task id's active Agents as nodes: one spawned by another Agent of the task under it, the rest at the top
// (in the order the task has them); seen keeps each Agent to one place in the task's subtree.
func (tb *treeBuild) agents(id string, seen map[[2]string]bool) []treeAgent {
	t := tb.todos[id].Todo
	var active []TodoAgent
	mine := map[[2]string]bool{}
	for _, a := range t.Agents {
		if a.Active() && !tb.agentHidden(a.MachineID, a.SessionID) {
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
		st := todoruntime.ShownState(c)
		if st == proto.StateNeedsYou && tb.heldOnly[[2]string{tb.s.canonical(machine), id}] {
			st = proto.StateWorking
		}
		n.Title, n.Agent, n.State, n.BackgroundWaiting = cmp.Or(c.Title, title), cmp.Or(agent, c.Agent), st, sidebar.SessionBackgroundWaiting(st, &c)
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

func (b *todoBook) closedDirectionRows(snap fleetinventory.TodoIndexSnapshot, initial map[string]bool, canonical func(string) string) []Todo {
	return resolvingAliases(canonical, func(aliases map[string]string) ([]Todo, []string) {
		b.mu.RLock()
		defer b.mu.RUnlock()
		return todobook.ClosedDirectionRows(b.todos, snap, initial, aliases)
	})
}
