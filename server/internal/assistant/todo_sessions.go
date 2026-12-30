package assistant

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/tokens"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The todos and the machines' session lists (sessions.changed, docs/assistant/todos.md "Whole-project linking and automatic linking", "Following spawned agents", "herdr marks and reconciling"): an online agent in a workspace linked to a todo, or spawned by an agent of one, joins it; the herdr panes of the agents that work for open todos carry the persona_todo marks (the node keeps them, todo.sync_session_tokens); the links keep the agents' titles and start errors for when they are gone from the lists. And what the hub shows of the todos: the report in the snapshot (TodoReport).

// Node methods the todos call through device.call.
const (
	deviceTodoTokens = "todo.sync_session_tokens" // {tokens: {session_id: {name: value}}} → {}
	// {session_id, close_terminal: true} → {closed}: the user's "Archive and close" (agent_archive_close.go); without close_terminal a node since #4754 only stops the agent.
	deviceSessionRetire = "session.retire"
	// {session_id, close_terminal: true, expected_rev, has_expected_rev, expected_updated_at, expected_pane_id} → {closed, guard_verified: true}: guarded idle terminal close (agent_archive_idle.go, node retire.go). Older nodes reject it with "unknown method" rather than executing an unguarded close.
	deviceSessionRetireGuarded = "session.retire_guarded"
	// {session_id, retire?} → {stopped}: the agent quits, its terminal stays (tasks_close.go, tasks_idle.go, supervise_leader.go; node retire.go). A node before #4754 does not know it: a refusal, nothing closed.
	deviceSessionStop = "session.stop"
)

// todosSessionsChanged: machine's node sent its session list.
func (s *Service) todosSessionsChanged(ctx context.Context, d DeviceSessions) {
	if !s.todosLoaded() { // read with the first snapshot; not on every list while the store can't be read
		return
	}
	s.moveSwitchedLinks(ctx, d.MachineID, d.Sessions)
	if s.autoLinkTodos(d.MachineID, d.Sessions, ctx) {
		s.linksChanged(ctx)
		s.todosChanged(ctx)
	}
	s.updateTodoAgentSnapshots(ctx, d.MachineID, d.Sessions)
	s.drainStoppedWorkspaceHolders(ctx, d.MachineID, d.Sessions)
	s.todos.tokens.Reconcile(d.MachineID, d.Connected, tokens.Rows(d.Sessions))
}

// moveSwitchedLinks moves a to-do's link to the session its conversation runs in after a switch to the other engine
// (taskapp.SwitchedLink, #34362): that session is linked with the source of the one it left, which is released into
// the to-do's history. The new link is written first, so a failure in between leaves the to-do with its Agent, and
// the next list releases what is left. Each write asks again with the write lock held: a link or a removal the user
// made since the list was read stands, and the old link is then kept.
func (s *Service) moveSwitchedLinks(ctx context.Context, machine string, sessions []proto.Session) {
	for _, c := range sessions {
		if len(c.EngineHistory()) == 0 {
			continue
		}
		decide := func() (from, id string, link bool, old TodoAgent) {
			row := func(id, sid string) (a TodoAgent) {
				if t := s.todos.todos[id]; t != nil {
					if i := slices.IndexFunc(t.Agents, func(a TodoAgent) bool { return a.MachineID == machine && a.SessionID == sid }); i >= 0 {
						a = t.Agents[i]
					}
				}
				return a
			}
			s.todos.mu.RLock()
			defer s.todos.mu.RUnlock()
			from, id, link = taskapp.SwitchedLink(c, sessions, func(sid string) string { return s.todos.activeBySession[[2]string{machine, sid}] },
				func(id, sid string) (string, string, bool) {
					a := row(id, sid)
					return a.Source, a.Via, a.DismissedAt != nil
				})
			return from, id, link, row(id, from)
		}
		from, id, link, old := decide()
		if from == "" {
			continue
		}
		still := func(link bool) func() bool {
			return func() bool { f, i, l, _ := decide(); return f == from && i == id && l == link }
		}
		var err error
		if link {
			err = s.linkTodoAgentMembership(ctx, id, machine, c.SessionID, taskapp.AgentTitle(c.Title), c.Cwd, c.Agent, "", old.Source, old.Via, todoAgentLinkMode{still: still(true)})
		}
		if err == nil {
			err = s.releaseStoppedAgents(ctx, id, []TodoAgent{old}, still(false))
		}
		s.logf("todos: %s follows its conversation from %s to %s on %s after an engine switch (relinked=%v, err=%v)", id, from, c.SessionID, machine, link, err)
	}
}

// pendingAutoLink is a link queued for the database.
type pendingAutoLink struct {
	todoID     string
	machineID  string
	sessionID  string
	title      string
	cwd        string
	agent      string
	startError string
	source     string
	via        string
	linkedAt   time.Time
	run        *db.TodoRun
	released   []string // the done todos it took part in, whose links it released
}

// undoAutoLink takes back in memory an automatic link the store did not keep (b.mu held): only while its entry is still the one item made (same LinkedAt, not dismissed). Then the entry goes, also when a hand link to another todo released it meanwhile (#2704), and the agent's active todo with it if that is still item's. One relinked by hand since has another LinkedAt and stays, with its active todo; one the user dismissed stays too (the unlink cleared that already). The links on done todos it released come back while the agent is linked to no todo (#2904): a link by hand since released them in the store as well. True when memory changed.
func (b *todoBook) undoAutoLink(item pendingAutoLink, now time.Time) bool {
	key := [2]string{item.machineID, item.sessionID}
	changed := false
	if target, ok := b.todos[item.todoID]; ok {
		kept := target.Agents[:0:0]
		for _, a := range target.Agents {
			if a.MachineID == item.machineID && a.SessionID == item.sessionID && a.LinkedAt.Equal(item.linkedAt) && a.DismissedAt == nil {
				continue
			}
			kept = append(kept, a)
		}
		if len(kept) != len(target.Agents) {
			target.Agents = kept
			target.UpdatedAt = now
			if b.activeBySession[key] == item.todoID {
				delete(b.activeBySession, key)
			}
			changed = true
		}
	}
	if len(item.released) == 0 || b.linkedNow(key) {
		return changed
	}
	for _, id := range item.released {
		t := b.todos[id]
		if t == nil {
			continue
		}
		for i := range t.Agents {
			a := &t.Agents[i]
			if a.MachineID == key[0] && a.SessionID == key[1] && a.DismissedAt == nil && a.ReleasedAt != nil && a.ReleasedAt.Equal(item.linkedAt) {
				a.ReleasedAt = nil
				t.UpdatedAt = now
				if t.DoneAt == nil { // reopened meanwhile: it works for it again
					b.activeBySession[key] = t.ID
				}
				changed = true
			}
		}
	}
	return changed
}

// linkedNow: the agent has a link that is neither released nor dismissed, on any todo (b.mu held).
func (b *todoBook) linkedNow(key [2]string) bool {
	for _, t := range b.todos {
		for _, a := range t.Agents {
			if a.MachineID == key[0] && a.SessionID == key[1] && a.ReleasedAt == nil && a.DismissedAt == nil {
				return true
			}
		}
	}
	return false
}

// delayedDoneCreationStore is the database's guarded automatic link for an exact done creation-id. Stores without it must not fall back to the manual upsert, which could override a newer manual membership.
type delayedDoneCreationStore interface {
	AutoLinkUnlinkedTodoAgentOfDoneTask(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, run *db.TodoRun) (bool, []string, error)
}

// linkDelayedDoneCreation handles a session whose persisted creation id names a card closed after its start outcome became unknown. It is not a general done-card auto-link: only that exact identity qualifies, prior/dismissed links are left alone, and the session does not fall through to workspace or chat adoption. handled means the done identity was recognized (including an already linked session), so the ordinary open-todo passes must skip it; linked reports a new retained link whose change notifications the outer autoLinkTodos caller publishes with the others.
func (s *Service) linkDelayedDoneCreation(machine string, c proto.Session, creationID, startError string, run *db.TodoRun) (handled, linked bool) {
	key := [2]string{machine, c.SessionID}
	s.todos.writing.Lock()
	s.todos.mu.RLock()
	target := s.todos.todos[creationID]
	done := target != nil && target.DoneAt != nil
	eligible := done && s.todos.activeBySession[key] == ""
	if eligible {
		for _, a := range target.Agents {
			if a.MachineID == machine && a.SessionID == c.SessionID {
				eligible = false // automatic links are never reactivated, including dismissed ones
				break
			}
		}
	}
	s.todos.mu.RUnlock()
	if !done {
		s.todos.writing.Unlock()
		return false, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if !eligible {
		s.todos.writing.Unlock()
		s.confirmPendingPlacement(ctx, creationID, machine, c.SessionID)
		s.retractStartUnknown(ctx, creationID)
		return true, false
	}
	linked, err := s.writeDelayedDoneCreation(ctx, creationID, machine, c, startError, time.Now().UTC(), run)
	s.todos.writing.Unlock()
	if err != nil {
		s.logf("todos: delayed creation-id link %s on %s/%s: %v", creationID, machine, c.SessionID, err)
	} else {
		s.confirmPendingPlacement(ctx, creationID, machine, c.SessionID)
	}
	// The exact done identity is confirmed on every handled path, not only after insertion. The provisional unknown result is stale even when membership was already present, dismissed, or guarded by a newer manual choice (#5732).
	s.retractStartUnknown(ctx, creationID)
	return true, linked
}

// writeDelayedDoneCreation persists an exact done creation-id with the same guards as every other automatic link. todoBook.writing is held. The database commits first; memory mirrors only an actual insert and its released ids, so a newer manual membership that made the guarded insert a no-op is never overridden locally either.
func (s *Service) writeDelayedDoneCreation(ctx context.Context, todoID, machine string, c proto.Session, startError string, linkedAt time.Time, run *db.TodoRun) (bool, error) {
	st := s.todoDB()
	if st == nil {
		if err := s.writeTodoAgentMembership(ctx, todoID, machine, c.SessionID, c.Title, c.Cwd, c.Agent, startError, "assistant_start", todoID, todoAgentLinkMode{allowDone: true, recoverStartFailed: startError == ""}); err != nil {
			return false, err
		}
		return true, nil
	}
	safe, ok := st.(delayedDoneCreationStore)
	if !ok {
		return false, fmt.Errorf("store lacks guarded done creation-id auto-link")
	}
	inserted, released, err := safe.AutoLinkUnlinkedTodoAgentOfDoneTask(ctx, todoID, machine, c.SessionID, c.Title, c.Cwd, c.Agent, startError, "assistant_start", todoID, linkedAt, run)
	if err != nil || !inserted {
		return false, err
	}
	syncIDs := append(slices.Clone(released), todoID)
	committedRevs := records.LinkRevisions(ctx, s.store(), syncIDs)
	recoveredFailed := false
	s.todos.mu.Lock()
	for _, oid := range released {
		if other := s.todos.todos[oid]; other != nil {
			other.ReleaseSession(machine, c.SessionID, linkedAt, linkedAt, false)
		}
	}
	if target := s.todos.todos[todoID]; target != nil {
		if startError == "" && target.FailedStart() {
			recoveredFailed = true
			s.todos.applyStartFailureLocked(target, nil, "", linkedAt, target.StateRevision+1)
			s.todos.activeBySession[[2]string{machine, c.SessionID}] = todoID
		}
		// The guarded insert proved no target row existed. Keep that rule in memory too: no dismissed row is revived.
		found := false
		for _, a := range target.Agents {
			found = found || a.MachineID == machine && a.SessionID == c.SessionID
		}
		if !found {
			target.Agents = append(target.Agents, TodoAgent{MachineID: machine, SessionID: c.SessionID, LinkedAt: linkedAt, Title: c.Title,
				Cwd: c.Cwd, Agent: c.Agent, StartError: startError, Source: "assistant_start", Via: todoID})
			target.UpdatedAt = linkedAt
		}
	}
	todobook.ApplyLinkRevisions(s.todos.todos, committedRevs)
	s.todos.unlockMutated(syncIDs...)
	if recoveredFailed {
		s.resolveCard(taskFailedCardID(todoID))
	}
	return true, nil
}

// autoLinkTodos links the online agents of machine that join a todo on their own: spawned by an agent of an open todo
// (persona_from, the session's spawn_from), or in a workspace linked to one; never one that works for another todo
// now, or that was ever on the todo (dismissed included). When todos.soft_binding is enabled, external sessions that
// declared free/unbound mode (such as free Orca /lead sessions) are not hijacked by automatic linking. Open-todo links
// are memory first, so the report says them at once, then go to the store and are undone when it fails; the delayed
// done-creation path above uses the direct durable write shared with the immediate start confirmations. True when any
// was linked, so the caller publishes every change.
func (s *Service) autoLinkTodos(machine string, sessions []proto.Session, contexts ...context.Context) bool {
	ctx := context.Background()
	if len(contexts) > 0 {
		ctx = contexts[0]
	}
	softBinding := s.todosConfig(ctx).SoftBindingOn()
	startErrors := s.startErrorsOf(machine, sessions)
	doneCreations := map[[2]string]bool{}
	creationRuns := map[[2]string]*db.TodoRun{}
	doneLinked := false
	for _, c := range sessions {
		if c.Status == proto.StatusOffline {
			continue
		}
		if creationID := c.CreationID(); creationID != "" {
			key := [2]string{machine, c.SessionID}
			run, loaded := s.stages().CreationRun(creationID)
			if !loaded {
				doneCreations[key] = true // retry this identity once its saved proof can be read
				continue
			}
			handled, linked := s.linkDelayedDoneCreation(machine, c, creationID, startErrors.of(c), run)
			doneCreations[key], creationRuns[key] = handled, run
			doneLinked = doneLinked || linked
		}
	}

	store := s.todoDB()
	s.todos.writing.Lock()
	now := time.Now().UTC()
	var pending []pendingAutoLink

	s.todos.mu.Lock()
	link := func(c proto.Session, target *Todo, source, via string, run *db.TodoRun) {
		for _, a := range target.Agents {
			if a.MachineID == machine && a.SessionID == c.SessionID {
				return // it was on this todo before (active, released or dismissed): not again
			}
		}
		// It works for no open todo: a link still active is on a done todo, which it only took part in now, as a link by
		// hand and the store have it (#2904).
		var released []string
		for oid, other := range s.todos.todos {
			if other.ReleaseSession(machine, c.SessionID, now, now, store == nil) {
				released = append(released, oid)
			}
		}
		hadActiveAgentBefore := target.HasRunningAgent()
		startError := startErrors.of(c)
		target.Agents = append(target.Agents, TodoAgent{MachineID: machine, SessionID: c.SessionID, LinkedAt: now, Title: c.Title,
			Cwd: c.Cwd, Agent: c.Agent, StartError: startError, Source: source, Via: via})
		s.todos.activeBySession[[2]string{machine, c.SessionID}] = target.ID
		target.UpdatedAt = now
		if store == nil && target.DoneAt == nil && startError == "" && !hadActiveAgentBefore {
			target.StateRevision++
		}
		s.tasks.rounds.Linked(target.ID, c, now, time.Time{}, source == "assistant_start") // a start's session has no turn before it
		s.todos.touched(append(slices.Clone(released), target.ID)...)
		pending = append(pending, pendingAutoLink{todoID: target.ID, machineID: machine, sessionID: c.SessionID, title: c.Title,
			cwd: c.Cwd, agent: c.Agent, startError: startError, source: source, via: via, linkedAt: now, run: run, released: released})
	}
	s.todos.seeBotmux(machine, sessions, now)
	byChat := s.todos.chatTodos(now)
	for _, c := range sessions {
		if c.Status == proto.StatusOffline {
			continue
		}
		if softBinding && isFreeExternalSession(c) {
			continue
		}
		key := [2]string{machine, c.SessionID}
		if doneCreations[key] || s.idleCloseFenceActive(machine, c.SessionID) {
			continue
		}

		// 1. Assistant start: a to-do made before session.start carries the same creation id. This links an
		// unanswered start without guessing from cwd or adopting a manually opened session (#5732).
		if creationID := c.CreationID(); creationID != "" && s.todos.activeBySession[key] == "" {
			if target, ok := s.todos.todos[creationID]; ok && target.DoneAt == nil {
				link(c, target, "assistant_start", creationID, creationRuns[key])
			}
		}

		// 2. Spawned derivation: <todo_id>@<parent machine>/<parent session>
		if todoID, parent, ok := strings.Cut(c.SpawnFrom, "@"); ok && s.todos.activeBySession[key] == "" {
			if target, ok := s.todos.todos[todoID]; ok && target.DoneAt == nil {
				link(c, target, "spawned", parent, nil)
			}
		}

		// 3. Space auto link
		if s.todos.activeBySession[key] == "" {
			if spKey := sessionSpaceKey(machine, c); spKey != "" {
				if targetID, ok := s.todos.spacesByKey[spKey]; ok {
					if target, ok := s.todos.todos[targetID]; ok && target.DoneAt == nil {
						link(c, target, "space", spKey, nil)
					}
				}
			}
		}

		// 3. botmux dispatch: the topic was opened by `botmux dispatch` from a session working for an open todo
		if c.Topic != "" && s.todos.activeBySession[key] == "" {
			if parent, ok := s.todos.dispatcherOf(c.Topic); ok && parent != key {
				if target, ok := s.todos.todos[s.todos.activeBySession[parent]]; ok && target.DoneAt == nil {
					link(c, target, "spawned", parent[0]+"/"+parent[1], nil)
				}
			}
		}

		// 4. botmux chat: the todo most of the chat's other online agents work for, by twice the next one at least
		if c.Chat != "" && s.todos.activeBySession[key] == "" {
			if targetID := taskapp.ChatMajority(byChat[c.Chat], key); targetID != "" {
				if target, ok := s.todos.todos[targetID]; ok && target.DoneAt == nil {
					link(c, target, "chat", c.Chat, nil)
				}
			}
		}
	}
	s.todos.mu.Unlock()
	s.todos.writing.Unlock()

	if len(pending) > 0 {
		if st := s.todoDB(); st != nil {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				undone := false
				for _, item := range pending {
					s.todos.writing.Lock()
					if item.source == "space" {
						s.todos.mu.RLock()
						current := false
						if target := s.todos.todos[item.todoID]; target != nil {
							for _, a := range target.Agents {
								if a.MachineID == item.machineID && a.SessionID == item.sessionID && a.LinkedAt.Equal(item.linkedAt) && a.ReleasedAt == nil && a.DismissedAt == nil && a.Source == "space" && s.todos.spacesByKey[a.Via] == item.todoID {
									item.via = a.Via // a workspace rename may have carried this pending link along
									current = true
									break
								}
							}
						}
						s.todos.mu.RUnlock()
						if !current {
							s.todos.mu.Lock()
							if s.todos.undoAutoLink(item, time.Now().UTC()) {
								undone = true
							}
							s.todos.unlockMutated(append(item.released, item.todoID)...)
							s.todos.writing.Unlock()
							continue // the move/unlink removed this pending link before it reached the store
						}
					}
					inserted, released, err := st.AutoLinkUnlinkedTodoAgent(ctx, item.todoID, item.machineID, item.sessionID, item.title, item.cwd,
						item.agent, item.startError, item.source, item.via, item.linkedAt, item.run)
					if err == nil && inserted {
						syncIDs := append(slices.Concat(item.released, released), item.todoID)
						if revs := records.LinkRevisions(ctx, s.store(), syncIDs); len(revs) > 0 {
							s.todos.mu.Lock()
							todobook.ApplyLinkRevisions(s.todos.todos, revs)
							s.todos.unlockMutated(syncIDs...)
						}
						s.todos.writing.Unlock()
						s.markRound(ctx, item.todoID, time.Time{})
						if item.source == "assistant_start" {
							s.confirmPendingPlacement(ctx, item.todoID, item.machineID, item.sessionID)
							s.retractStartUnknown(ctx, item.todoID)
						}
						continue
					}
					// The store has it otherwise (an error, a row memory did not know of: one just dismissed, or a link by hand since).
					s.logf("todos: auto-link %s on %s/%s not kept (rolling back): %v", item.todoID, item.machineID, item.sessionID, err)
					s.todos.mu.Lock()
					if s.todos.undoAutoLink(item, time.Now().UTC()) {
						undone = true
					}
					s.todos.unlockMutated(append(item.released, item.todoID)...)
					s.todos.writing.Unlock()
				}
				if undone {
					s.linksChanged(ctx)
					s.todosChanged(ctx)
				}
			}()
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			for _, item := range pending {
				if s.markRound(ctx, item.todoID, time.Time{}); item.source == "assistant_start" {
					s.confirmPendingPlacement(ctx, item.todoID, item.machineID, item.sessionID)
					s.retractStartUnknown(ctx, item.todoID)
				}
			}
		}
	}
	if doneLinked || len(pending) > 0 {
		// The automatic SpawnFrom/membership link changes card ownership exactly like the manual link: advance the
		// generation so an in-flight gone-reviewer migration re-resolves instead of committing a stale route.
		s.fleet.cards.ChangeOwnership()
	}
	return doneLinked || len(pending) > 0
}

// isFreeExternalSession reports whether c is an external session that declared free/unbound mode (e.g. an external
// Orca /lead session not started by Persona and not explicitly spawned from a todo), which soft_binding leaves alone
// during automatic linking. Explicit user-initiated space linking deliberately does not use this predicate.
func isFreeExternalSession(c proto.Session) bool {
	switch strings.ToLower(strings.TrimSpace(c.Origin)) {
	case "free", "unbound", "standalone":
		return true
	}
	switch strings.ToLower(strings.TrimSpace(c.SpawnFrom)) {
	case "none", "free", "unbound", "standalone":
		return true
	}
	if c.StartedByPersona || strings.Contains(c.SpawnFrom, "@") || c.CreationID() != "" {
		return false
	}
	if c.Host == host.Orca || c.SpaceKind == host.Orca || host.ParsePane(c.PaneID).Kind == host.Orca {
		return true
	}
	for _, s := range []string{c.Title, c.SlotName, c.AgentName} {
		if hasLeadSessionMarker(s) {
			return true
		}
	}
	return false
}

// hasLeadSessionMarker recognizes a standalone /lead token or a [Lead] prefix. Matching only the prefix of
// /leaderboard or /leads would treat ordinary sessions as free external lead sessions.
func hasLeadSessionMarker(value string) bool {
	s := strings.ToLower(strings.TrimSpace(value))
	if strings.HasPrefix(s, "[lead]") {
		return true
	}
	for start := 0; start < len(s); {
		rel := strings.Index(s[start:], "/lead")
		if rel < 0 {
			return false
		}
		i := start + rel
		end := i + len("/lead")
		beforeOK := i == 0 || !isLeadWordByte(s[i-1])
		afterOK := end == len(s) || !isLeadWordByte(s[end])
		if beforeOK && afterOK {
			return true
		}
		start = i + 1
	}
	return false
}

func isLeadWordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_'
}

// updateTodoAgentSnapshots keeps the title and start error of the agents that work for todos as their sessions now
// say (written in the background, once per agent at a time).
func (s *Service) updateTodoAgentSnapshots(ctx context.Context, machine string, list []proto.Session) {
	type update struct{ sessionID, title, startError string }
	var needUpdate []update
	startErrors := s.startErrorsOf(machine, list)
	s.todos.mu.Lock()
	for _, c := range list {
		key := [2]string{machine, c.SessionID}
		if s.todos.snapshotSyncing[key] {
			continue // deduplicate in-flight writes
		}
		t := s.todos.todos[s.todos.activeBySession[key]]
		if t == nil {
			continue
		}
		for _, a := range t.Agents {
			if a.MachineID == machine && a.SessionID == c.SessionID && a.ReleasedAt == nil {
				title := taskapp.AgentTitle(c.Title)
				titleChanged := title != "" && title != a.Title
				if startError := startErrors.of(c); titleChanged || startError != a.StartError {
					newTitle := a.Title
					if titleChanged {
						newTitle = title
					}
					s.todos.snapshotSyncing[key] = true
					needUpdate = append(needUpdate, update{c.SessionID, newTitle, startError})
				}
				break
			}
		}
	}
	s.todos.mu.Unlock()
	if len(needUpdate) == 0 {
		return
	}
	st := s.todoDB()
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		changed := false
		for _, item := range needUpdate {
			key := [2]string{machine, item.sessionID}
			var err error
			if st != nil {
				err = st.UpdateTodoAgentSnapshot(ctx, machine, item.sessionID, item.title, item.startError)
			}
			s.todos.mu.Lock()
			delete(s.todos.snapshotSyncing, key)
			if err == nil {
				changed = true
				if t := s.todos.todos[s.todos.activeBySession[key]]; t != nil {
					for i := range t.Agents {
						if t.Agents[i].MachineID == machine && t.Agents[i].SessionID == item.sessionID && t.Agents[i].ReleasedAt == nil {
							if item.title != "" {
								t.Agents[i].Title = item.title
							}
							t.Agents[i].StartError = item.startError
							break
						}
					}
					t.UpdatedAt = time.Now().UTC()
				}
			} else {
				s.logf("todos: snapshot update %s/%s failed: %v", machine, item.sessionID, err)
			}
			s.todos.mu.Unlock()
		}
		if changed {
			s.todosChanged(ctx)
		}
	}()
}

// ---- the herdr marks ----

// todoTokenSessions reads a live list when reconnect did not supply one. Display rows may still be from the
// previous connection and cannot establish that the returning node has no panes to mark.
func (s *Service) todoTokenSessions(ctx context.Context, machine string, connected time.Time) ([]proto.Session, error) {
	if connected.IsZero() {
		return s.sessions(ctx, machine)
	}
	var got struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := s.nodeCall(ctx, machine, DeviceSessionsList, map[string]any{}, &got); err != nil {
		return nil, err
	}
	return s.deletionRows(ctx, machine, got.Sessions, false), nil
}

// syncLinkedTodoTokens: the links changed: the machines whose agents' links look different from the last time get
// their marks again.
func (s *Service) syncLinkedTodoTokens() {
	now := map[[2]string]string{}
	s.todos.mu.RLock()
	for key, id := range s.todos.activeBySession {
		if t := s.todos.todos[id]; t != nil && t.DoneAt == nil {
			now[key] = t.ID + "\x00" + t.Title
		}
	}
	s.todos.mu.RUnlock()
	s.todos.tokens.LinksChanged(now)
}

// wireTokenSync binds the token-sync owner to the service's context, session list, expected-tokens and node send.
// start launches each reconcile loop; production uses a plain goroutine, test fixtures count loops with a WaitGroup.
func (s *Service) wireTokenSync(start func(func())) {
	s.todos.tokens = tokens.New(
		func() context.Context { return s.runCtx() },
		s.todoTokenSessions,
		s.expectedTodoTokens,
		func(ctx context.Context, machine string, expected map[string]map[string]string) error {
			return s.call(ctx, machine, deviceTodoTokens, map[string]any{"tokens": expected}, nil)
		},
		s.logf,
		start,
	)
}

// expectedTodoTokens are the marks of machine's online herdr panes whose agents work for open todos, by session id
// (#873).
func (s *Service) expectedTodoTokens(machine string, list []tokens.Row) map[string]map[string]string {
	byID := make(map[string]tokens.Row, len(list))
	for _, c := range list {
		byID[c.SessionID()] = c
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	expected := make(map[string]map[string]string)
	for key, todoID := range s.todos.activeBySession {
		if key[0] != machine {
			continue
		}
		t, ok := s.todos.todos[todoID]
		if !ok || t.DoneAt != nil {
			continue
		}
		c, ok := byID[key[1]]
		if !ok || c.Status() == proto.StatusOffline || c.PaneID() == "" {
			continue
		}
		// only herdr host panes receive metadata tokens
		if c.SpaceKind() != "" && c.SpaceKind() != host.Herdr || host.ParsePane(c.PaneID()).Kind != host.Herdr {
			continue
		}
		expected[key[1]] = map[string]string{
			"persona_todo":     t.Title,
			"persona_todo_ref": fmt.Sprintf("%s@%s/%s", t.ID, machine, key[1]),
		}
	}
	return expected
}

// ---- what the hub shows ----

// quietKeep is how long after its task was done an agent of a quiet task stays quiet in the report (the hub's pushes
// leave it out); older ones are dropped to keep the report small.
const quietKeep = 7 * 24 * time.Hour

// todoReport is the report for the snapshot; nil when the todos can't be read.
func (s *Service) todoReport(ctx context.Context) *TodoReport {
	if s.ensureTodosLoaded(ctx) != nil {
		return nil
	}
	return s.loadedTodoReport()
}

// loadedTodoReport is todoReport without loading: nil while the to-dos are not loaded (the snapshot's, under a lock a
// load's hooks would take again).
func (s *Service) loadedTodoReport() *TodoReport {
	now := time.Now()
	origins := s.todos.originWork(now, s.briefingHolds) // before s.todos.mu (#39237)
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	if !s.todos.loaded {
		return nil
	}
	var b fleetinventory.TodoReportBuilder
	for key, id := range s.todos.activeBySession {
		if t := s.todos.todos[id]; t != nil && t.DoneAt == nil {
			link := todoLinkOf(t, key, true)
			link.Task = t.Origin != ""
			b.Open(link)
		}
	}
	for _, t := range s.todos.todos {
		// A closed task still identifies its writable Agent conversation. The link carries the cancelled outcome.
		if t.DoneAt == nil {
			continue
		}
		for _, a := range t.Agents {
			key := [2]string{a.MachineID, a.SessionID}
			if a.DismissedAt != nil || s.todos.activeBySession[key] != "" {
				continue
			}
			link := todoLinkOf(t, key, now.Sub(*t.DoneAt) <= quietKeep)
			link.Task, link.Cancelled = t.Origin != "", t.Cancelled()
			b.Closed(link, *t.DoneAt)
		}
	}
	return b.Report(origins, s.quietSessionsLocked(now))
}

// todoLinkOf is to-do t on session key; recent: it still says when it was put on a supervised task.
func todoLinkOf(t *Todo, key [2]string, recent bool) TodoLink {
	link := TodoLink{MachineID: key[0], SessionID: key[1], TodoID: t.ID, Title: t.Title, Dispatched: t.Origin != "" && slices.ContainsFunc(t.Agents, func(a TodoAgent) bool {
		return a.MachineID == key[0] && a.SessionID == key[1] && a.DismissedAt == nil && fleetinventory.DispatchedSource(a.Source)
	})}
	if recent && t.Origin != "" && t.Supervision != nil && t.Supervision.Supervisor != "" {
		link.Supervised = true
		link.LinkedAt = fleetinventory.LinkedAt(func(yield func(time.Time) bool) {
			for _, a := range t.Agents {
				if a.MachineID == key[0] && a.SessionID == key[1] && a.DismissedAt == nil && !yield(a.LinkedAt) {
					return
				}
			}
		}, t.CreatedAt)
	}
	return link
}

// originWorkChanged reports whether the current todo-only conversation work differs from the last published report.
func (s *Service) originWorkChanged() bool {
	next := s.todos.originWork(time.Now(), s.briefingHolds)
	r := &s.fleet.rep
	r.mu.RLock()
	old := r.originWork
	r.mu.RUnlock()
	return !fleetinventory.SameOriginWork(old, next)
}

// quietSessionsLocked are quiet tasks' agents (#1731, done ones within quietKeep) kept out of pushes and badges,
// spared when working for a non-quiet todo; the main conversation is never quiet. s.todos.mu is held (read).
func (s *Service) quietSessionsLocked(now time.Time) map[[2]string]bool {
	out := map[[2]string]bool{}
	for _, t := range s.todos.todos {
		if !t.Quiet || t.DoneAt != nil && now.Sub(*t.DoneAt) > quietKeep {
			continue
		}
		for _, a := range t.Agents {
			if a.DismissedAt == nil {
				out[[2]string{a.MachineID, a.SessionID}] = true
			}
		}
	}
	for key, id := range s.todos.activeBySession {
		if t := s.todos.todos[id]; out[key] && t != nil && !t.Quiet {
			delete(out, key)
		}
	}
	for key := range s.reviewerSessionsLocked() { // a review's reviewer never pushes (supervise_autoreview.go)
		out[key] = true
	}
	if cfg, ok := s.cachedSettingsRead(); ok && cfg.Main != "" { // never quiet: owner cards there must push (#33115)
		delete(out, [2]string{s.canonical(cfg.mainRouteMachine()), cfg.Main})
	}
	return out
}

// botmuxSeen is what a machine's last list said of its botmux sessions: each one's Feishu chat (the online ones) and
// the topics each one dispatched, by the topic's root message; at, when the list came.
type botmuxSeen struct {
	chats      map[string]string // session id -> chat
	dispatched map[string]string // topic root -> the session that dispatched it
	at         time.Time
}

// botmuxChatStale: a machine whose last list is older votes no more in its chats (live agents list every 10 s at least).
const botmuxChatStale = 10 * time.Minute

// seeBotmux keeps machine's botmux sessions from its list (b.mu held); offline ones dispatch still.
func (b *todoBook) seeBotmux(machine string, sessions []proto.Session, now time.Time) {
	seen := botmuxSeen{chats: map[string]string{}, dispatched: map[string]string{}, at: now}
	for _, c := range sessions {
		if c.Chat != "" && c.Status != proto.StatusOffline && c.Status != proto.StatusUnknown {
			seen.chats[c.SessionID] = c.Chat
		}
		for _, topic := range c.Dispatched {
			seen.dispatched[topic] = c.SessionID
		}
	}
	if b.botmux == nil {
		b.botmux = map[string]botmuxSeen{}
	}
	if len(seen.chats) == 0 && len(seen.dispatched) == 0 {
		delete(b.botmux, machine)
		return
	}
	b.botmux[machine] = seen
}

// dispatcherOf is the session that dispatched topic, of the first machine by id that knows it (b.mu held).
func (b *todoBook) dispatcherOf(topic string) ([2]string, bool) {
	machines := make([]string, 0, len(b.botmux))
	for machine := range b.botmux {
		machines = append(machines, machine)
	}
	sort.Strings(machines)
	for _, machine := range machines {
		if sid, ok := b.botmux[machine].dispatched[topic]; ok {
			return [2]string{machine, sid}, true
		}
	}
	return [2]string{}, false
}

// chatTodos is, by chat, the open todo each online botmux agent there works for (b.mu held): not those it took by
// this rule (they would vote for themselves, and a todo would spread through a chat from one agent), nor those of a
// machine not heard from lately.
func (b *todoBook) chatTodos(now time.Time) map[string]map[[2]string]string {
	out := map[string]map[[2]string]string{}
	for machine, seen := range b.botmux {
		if now.Sub(seen.at) > botmuxChatStale {
			continue
		}
		for sid, chat := range seen.chats {
			key := [2]string{machine, sid}
			if id := b.activeBySession[key]; id != "" && !b.byChat(id, key) {
				if out[chat] == nil {
					out[chat] = map[[2]string]string{}
				}
				out[chat][key] = id
			}
		}
	}
	return out
}

// byChat: the agent works for todo id because of its chat (source "chat") (b.mu held).
func (b *todoBook) byChat(id string, key [2]string) bool {
	if t := b.todos[id]; t != nil {
		for _, a := range t.Agents {
			if a.MachineID == key[0] && a.SessionID == key[1] && a.ReleasedAt == nil && a.DismissedAt == nil {
				return a.Source == "chat"
			}
		}
	}
	return false
}

// sessionStartErrors are the start_error of a session list's coded refusals as the apps get them (decorateInventory),
// by session: the hub's sentence in the user's language, naming the machine (#1642). A todo's agent keeps the same.
type sessionStartErrors map[string]string

// of is c's start_error: its sentence when it has one, else the node's text.
func (e sessionStartErrors) of(c proto.Session) string {
	if text, ok := e[c.SessionID]; ok {
		return text
	}
	return c.StartError
}

// startErrorsOf words list's coded refusals on machine (nil: none has one). Before any lock: it reads the settings.
func (s *Service) startErrorsOf(machine string, list []proto.Session) sessionStartErrors {
	var out sessionStartErrors
	var lang i18n.Lang
	for _, c := range list {
		if c.StartErrorCode == "" {
			continue
		}
		if out == nil {
			out, lang = sessionStartErrors{}, s.lang(context.Background())
		}
		out[c.SessionID] = startfailure.Text(lang, s.machineName(machine), c)
	}
	return out
}
