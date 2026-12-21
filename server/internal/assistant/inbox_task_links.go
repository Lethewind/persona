package assistant

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxfollow/inboxfollowadapt"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (s *Service) inboxTodoLinkReader() func(context.Context, []string) ([]db.InboxTodoLink, error) {
	if store, ok := s.store().(inboxview.TodoLinkStore); ok {
		return store.InboxTodoLinks
	}
	s.todos.mu.RLock()
	hasTodos := len(s.todos.todos) > 0 || !s.todos.loaded && s.todoDB() != nil
	s.todos.mu.RUnlock()
	if hasTodos {
		return s.inboxTodoBacklinks
	}
	return nil
}

func (s *Service) inboxTodoBacklinks(ctx context.Context, ids []string) ([]db.InboxTodoLink, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, err
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	return taskapp.BuildInboxBacklinks(ids, slices.Collect(maps.Values(s.todos.todos)), func(t *Todo) (string, string) { return t.ID, t.InboxItem }), nil
}

func (s *Service) inboxTodoSummaries(ctx context.Context, ids, backlinks map[string]bool) (inboxview.TaskBatch, error) {
	ctx = s.moduleRuntime.Capture(ctx)
	cfg, _ := s.settingsLastGood(ctx)
	rows, err := s.collectTodoReadRows(ctx, false, false, ids, zoneOf(cfg.Timezone))
	if err != nil {
		return inboxview.TaskBatch{}, err
	}
	views := s.projectTodoReads(ctx, rows, s.todoViewNow(), nil, cfg, false, false)
	if views.err != nil || views.taskListErr != nil {
		return inboxview.TaskBatch{}, errors.Join(views.err, views.taskListErr)
	}
	tasks, personal, hints := make(map[string]assistantwire.TaskSummary), make(map[string]assistantwire.InboxLinkedPersonalTodo), make(map[string]inboxview.TaskOwnerHints)
	// Without the personal checklist, Tasks lists every owner to-do (#26743): each linked one is a task, shown once.
	modules := s.moduleKernel(ctx)
	checklist, listedIDs := modules.Loaded(modapi.PersonalTodosModule), []string(nil)
	for i, row := range rows {
		view := views.tasks[i]
		if view.listed {
			tasks[row.ID] = view.summary
			listedIDs = append(listedIDs, row.ID)
			agentMID, agentSID := activeTaskAgent(row.Agents)
			hints[row.ID] = inboxview.TaskHintsFromFacts(row.DirectionID, agentMID, agentSID, &views.facts[i], view.view, view.wait, view.summary)
		}
		if captured, ok := backlinks[row.ID]; ok && checklist && !isAskTodo(row.ID) && !row.isConcern() && personalTodoMember(row.Todo, view.listed, captured) {
			personal[row.ID] = assistantwire.InboxLinkedPersonalTodo{ID: wireids.TodoID(row.ID), Title: row.Title, Done: row.DoneAt != nil}
		}
	}
	if len(listedIDs) == 0 {
		return inboxview.NewTaskBatch(tasks, personal), nil
	}
	var wsStore inboxview.TaskWorkspaceProgressStore
	if modules.Loaded("task-workspace") {
		wsStore, _ = s.store().(inboxview.TaskWorkspaceProgressStore)
	}
	return inboxview.AttachWorkspaceProgress(ctx, wsStore, inboxview.NewTaskBatch(tasks, personal), listedIDs, hints, s.inboxOwnerDirectory(ctx, cfg), s.logf), nil
}

func activeTaskAgent(agents []TodoAgent) (wireids.MachineID, wireids.SessionID) {
	return taskapp.SelectPrimaryActiveAgent(agents, func(a TodoAgent) (bool, bool, time.Time, string, string) {
		return a.active() && a.StartError == "", a.Source == sourceLeader, a.LinkedAt, a.MachineID, a.SessionID
	})
}

func (s *Service) inboxOwnerDirectory(ctx context.Context, cfg Settings) inboxview.OwnerDirectory {
	_, leaderNames := s.currentLeaders(ctx, cfg)
	mainMachine, defaultMachine := wireids.MachineID(cfg.mainRouteMachine()), wireids.MachineID(cmp.Or(cfg.MachineID, cfg.mainRouteMachine()))
	archived, _ := s.archiveSnapshot(ctx)
	deleted, _ := s.deletedConversationsSnapshot(ctx)
	delPairs := taskapp.CollectMapValues(deleted, func(_ string, row deletedConversation) ([2]string, bool) {
		return [2]string{row.ID, row.Machine}, !row.Hidden
	})
	var refs []inboxview.DirectionRef
	b := &s.directions
	b.mu.Lock()
	if s.directionsLocked(ctx) {
		refs = taskapp.CollectMapValues(b.m, func(id string, d *direction) (inboxview.DirectionRef, bool) {
			if d == nil {
				return inboxview.DirectionRef{}, false
			}
			return inboxview.NewDirectionRef(id, cmp.Or(leaderNames[id], d.Name), wireids.MachineID(cmp.Or(d.MachineID, string(defaultMachine))), wireids.SessionID(id), d.Outside != nil, d.EndedAt != nil), true
		})
	}
	b.mu.Unlock()
	return inboxview.PopulateOwnerDirectory(mainTitle, mainMachine, defaultMachine, wireids.SessionID(cfg.Main), slices.Collect(maps.Keys(archived)), delPairs, s.sameMachine, refs, leaderNames)
}

var inboxTaskURL = lazyre.New(`https?://[^\s<>"\x60]+`)

func inboxLinkRef(raw string) (string, string) { return taskapp.InboxLinkRef(raw) }
func taskText(t Todo) string {
	return t.PRURL + "\n" + strings.Join(t.PRs, "\n") + "\n" + t.Title + "\n" + t.Notes
}
func matchTaskOf(t Todo) taskapp.MatchTask {
	return taskapp.NewMatchTask(t.ID, t.PRURL, t.PRs, t.Title, t.Notes, func(repo string) bool { return taskOfRepo(t, repo) })
}
func inboxItemLinkMeta(it *InboxItem) (source, title, rawURL string, provider assistantwire.ExternalProvider) {
	if it == nil {
		return "", "", "", ""
	}
	source, title = it.Source, clipRunesTo(strings.TrimSpace(it.Title), 200)
	if it.Connector != nil {
		rawURL = firstNonEmpty(it.Connector.URL, it.Connector.OpenURL)
	}
	if len(it.ExternalPath) > 0 {
		provider = it.ExternalPath[0].Provider
	}
	return source, title, rawURL, provider
}
func connectorURL(it *InboxItem) string {
	if it.Connector == nil {
		return ""
	}
	return it.Connector.URL
}
func inboxItemNumber(it *InboxItem) uint64 {
	if it.Connector == nil {
		return 0
	}
	return taskapp.InboxItemNumber(it.Source, it.Connector.Thread)
}

// inboxTaskLinkInputsOf is what links item it to a task; an item about PRs (inboxItemPRs) links by those PRs alone.
func inboxTaskLinkInputsOf(it *InboxItem) taskapp.InboxTaskLinkInputs {
	c := cmp.Or(it.Connector, &InboxConnector{})
	prs, _ := inboxItemPRs(it)
	return taskapp.NewInboxTaskLinkInputs(it.Source, it.Title, it.Preview, it.Context, c.URL, c.Thread, c.Tags).About(prs)
}

// inboxItemPRs is which PRs item it is about (taskapp.InboxItemPRs): a mail's by its text (inboxItemTexts), any other's by its links.
func inboxItemPRs(it *InboxItem) (prs []string, own bool) {
	if it.Connector != nil || it.Mail == nil {
		return taskapp.InboxItemPRs(inboxConnectorLinks(it.Connector), "", nil)
	}
	return taskapp.InboxItemPRs(nil, it.Mail.MessageID, inboxItemTexts(it))
}

// inboxForeignPR says Inbox item `item`, about pull requests prs (inboxItemLinksNow), is a PR task t neither delivers (none
// of them) nor came from, or t's PR roles are unread (inboxForeignPRChecked tells which): another task's business.
func (s *Service) inboxForeignPR(ctx context.Context, t Todo, item string, prs []string) bool {
	foreign, err := s.inboxForeignPRChecked(ctx, t, item, prs)
	return foreign || err != nil
}
func (s *Service) inboxForeignPRChecked(ctx context.Context, t Todo, item string, prs []string) (bool, error) {
	if prs = taskapp.PRKeys(prs); t.InboxItem == item || len(prs) == 0 {
		return false, nil
	} else if cur, ok := s.todoNow(t.ID); ok {
		delivery, err := s.todoDeliveryPRs(ctx, cur)
		return !slices.ContainsFunc(delivery, func(raw string) bool { return slices.Contains(prs, normalizePRKey(raw)) }), err
	}
	return true, nil
}

// inboxItemLinksNow is the PRs Inbox item `item` is about now or, once it left the Inbox, the ones carried (else its url).
func (s *Service) inboxItemLinksNow(item, url string, carried ...string) []string {
	s.inbox.mu.Lock()
	defer s.inbox.mu.Unlock()
	if it := s.inbox.items[item]; it != nil {
		prs, _ := inboxItemPRs(it)
		return prs
	} else if carried != nil {
		return carried
	}
	return []string{url}
}

func (s *Service) inboxTaskDeliversPR(ctx context.Context, id, pr string) bool {
	todo, ok := s.todoNow(id)
	if !ok {
		return false
	}
	delivery, err := s.todoDeliveryPRs(ctx, todo)
	return err == nil && slices.ContainsFunc(delivery, func(raw string) bool { return normalizePRKey(raw) == pr })
}

func (b *inboxBook) inboxClosesIndexLocked(excluded func(*InboxItem) bool) map[string][]uint64 {
	out := map[string][]uint64{}
	for _, it := range b.items {
		if !strings.Contains(connectorURL(it), "/pull/") || excluded != nil && excluded(it) {
			continue
		}
		b.taskLinkCache.Lookup(it.ID, inboxTaskLinkInputsOf(it)).AddClosingIssues(out)
	}
	return out
}

func (s *Service) inboxVisibilityProviders(visCfg *assistantwire.InboxVisibilityConfig) map[string]bool {
	if visCfg == nil || !visCfg.DirectChats && len(visCfg.Chats) == 0 {
		return nil
	}
	out := map[string]bool{}
	s.inbox.mu.Lock()
	for _, it := range s.inbox.items {
		if it != nil {
			out[it.Source] = false
		}
	}
	for _, m := range s.inbox.mutes {
		out[m.Source] = false
	}
	for _, p := range s.inbox.policies {
		out[p.Source] = false
	}
	s.inbox.mu.Unlock()
	return inboxcontext.ResolveProviders(visCfg, out, s.inboxVisibilityProviderAllowed)
}

// linkInboxTaskURLs runs before the AI twin's switch: exact task links need neither triage nor a model. Keep
// existing links, leave ambiguous matches to the judge, and persist new links before notifying their supervisors. An
// existing automatic link to an open task is cleared when the item is a reference or no longer fits the task's
// repository scope (inbox_task_scope.go, #6424).
func (s *Service) linkInboxTaskURLs(ctx context.Context) {
	fullCfg, err := s.inboxConfigFresh(ctx)
	if err != nil || s.ensureTodosLoaded(ctx) != nil {
		return
	}
	visCfg, followAcceptedPRs := fullCfg.Visibility, s.inboxSignalsOn(ctx)
	providerAllowed, idx := s.inboxVisibilityProviders(visCfg), taskapp.NewInboxTaskIndex()
	tasks, err := s.todos.read(ctx, nil, func(t *Todo) bool {
		return !t.Cancelled() && !isAskTodo(t.ID) && (t.DoneAt == nil || followAcceptedPRs && taskAcceptedForFeedback(*t))
	})
	if err != nil {
		return
	}
	var ids []string
	indexed := map[string]Todo{}
	for _, t := range tasks {
		ids, indexed[t.ID] = append(ids, t.ID), t
	}
	if _, ok := s.store().(todoRepositoryStore); ok {
		for _, todo := range tasks {
			if todo.DoneAt != nil {
				continue
			}
			for _, agent := range todo.Agents {
				if agent.ReleasedAt == nil && agent.DismissedAt == nil {
					if e, found := s.workEntry([2]string{agent.MachineID, agent.SessionID}); found {
						if err := s.importTaskRepositoryArtifacts(ctx, e); err != nil {
							s.logf("task %s: artifact repository links not saved: %v", todo.ID, err)
						}
					}
				}
			}
		}
	}
	repositories, err := s.openTodoRepositories(ctx, ids)
	seen, seenErr := taskapp.LinkReceipts(ctx, s.store(), ids)
	if err = errors.Join(err, seenErr); err != nil {
		s.logf("inbox: task repository links could not be read: %v", err)
		return
	}
	excludedOf := map[string]map[string]bool{}
	acceptedPRs := idx.IndexLinkTasks(len(tasks), func(i int) (string, *time.Time, []string, taskapp.MatchTask) {
		t, excluded := tasks[i], repository.ExcludedPRKeys(repositories[tasks[i].ID], seen[tasks[i].ID], normalizePRKey)
		excludedOf[t.ID] = excluded
		t.PRURL, t.PRs = "", slices.DeleteFunc(append(slices.Clone(t.PRs), t.PRURL), func(u string) bool { return excluded[normalizePRKey(u)] })
		return t.ID, t.DoneAt, t.PRs, matchTaskOf(t) // without the PRs it references or removed: the delivering task's
	}, repositories, triageNormalizePRURL)
	b, linked, candItems := &s.inbox, map[*InboxItem]bool{}, map[string]*InboxItem{}
	var (
		writes      []*inboxWrite
		items, done []*InboxItem
		unlinked    []string
		closes      map[string][]uint64
		candidates  []taskapp.URLCandidate
	)
	itemVisExcludedLocked := func(it *InboxItem) bool {
		return providerAllowed != nil && !providerAllowed[it.Source] || inboxVisibilityWithMembersExcludedLocked(b, it, visCfg)
	}
	b.mu.Lock()
	b.taskLinkCache.Prune(func(id string) bool { return b.items[id] != nil })
	for _, it := range b.items {
		if itemVisExcludedLocked(it) || it.externallyRouted() || !inboxTaskLinkEligible(it) {
			continue
		}
		if !it.open() {
			if it.Agent != nil && it.Agent.TodoID != "" {
				done = append(done, it)
			}
			continue
		}
		if a := it.Agent; a != nil && a.TodoID != "" { // what was forwarded to the task stays, a PR's while it still waits on it
			prs, _ := inboxItemPRs(it)
			t, ok := indexed[a.TodoID]
			if wait, _ := inboxForwardWait(t); ok && t.InboxItem != it.ID && (it.TodoForward == nil || it.TodoForward.TodoID != a.TodoID ||
				len(prs) > 0 && !taskapp.WaitsOnPR(wait, it.Kind, prs, excludedOf[t.ID])) {
				repo := inboxScopeOf(it).repo
				if idx.OutsideTaskScope(t.ID, connectorURL(it), prs, repo, inboxItemNumber(it), t.DoneAt != nil, repo != "" && taskOfRepo(t, repo), repositories[t.ID]) {
					w := beginWrite(it)
					unlinked, a.TodoID = append(unlinked, it.ID+" from "+a.TodoID), ""
					b.settle(w)
					writes = append(writes, w)
					continue
				}
			}
		}
		if it.Agent == nil || it.Agent.TodoID == "" {
			if closes == nil {
				closes = b.inboxClosesIndexLocked(itemVisExcludedLocked)
			}
			entry := b.taskLinkCache.Lookup(it.ID, inboxTaskLinkInputsOf(it))
			if id := idx.MatchWithAcceptedPR(entry, closes, inboxOpenPR(it), func(u string) string { return acceptedPRs[u] }); id != "" {
				src, title, rawURL, prov := inboxItemLinkMeta(it)
				candidates, candItems[it.ID] = append(candidates, taskapp.NewURLCandidate(it.ID, id, src, title, rawURL, prov)), it
			}
		}
		if it.Agent != nil && it.Agent.TodoID != "" {
			items = append(items, it)
		}
	}
	b.mu.Unlock()
	admitted := taskapp.PersistURLCandidates(ctx, s.store(), s.logf, candidates, time.Now().UTC())
	if len(admitted) > 0 {
		b.mu.Lock()
		for _, c := range admitted {
			it := candItems[c.ItemID()]
			if b.items[c.ItemID()] != it || !it.open() || itemVisExcludedLocked(it) || it.externallyRouted() || !inboxTaskLinkEligible(it) || it.Agent != nil && it.Agent.TodoID != "" {
				continue
			}
			w := beginWrite(it)
			if it.Agent == nil {
				it.Agent = &InboxAgent{State: AgentSkipped}
			}
			it.Agent.TodoID, it.Agent.TaskMatchOf, it.Agent.TaskMatchHigh = c.TodoID(), "", false
			b.settle(w)
			writes, linked[it] = append(writes, w), true
			if !slices.Contains(items, it) {
				items = append(items, it)
			}
		}
		b.mu.Unlock()
	}
	for _, u := range unlinked {
		s.logf("inbox: unlinked %s: the item's repository link is outside the task's routing scope", u)
	}
	failed := s.saveWrites(ctx, writes, "its task URL link")
	kept := slices.DeleteFunc(items, func(it *InboxItem) bool { return failed[it.ID] })
	if len(admitted) > 0 && s.inboxTodoForwardOn(ctx) {
		s.forwardInboxSoon(ctx)
	}
	s.superviseInbox(ctx, kept, linked)
	s.fileTaskDone(ctx, kept)
	healFollowUpAskTasks(ctx, s, visCfg, providerAllowed)
	s.followContinuations(ctx, done)
}

func todoTerminalEvent(t Todo) taskapp.TerminalEvent {
	return taskapp.NewTodoTerminalEvent(t.ID, t.Title, t.InboxItem, t.DoneReason, t.CancelledReason, t.StartError, t.Cancelled(), t.DoneAt, t.CancelledAt, t.UpdatedAt).
		ForItemType(t.ItemType, t.DoneAt, t.Cancelled(), t.StartError, t.isConcern(), isAskTodo(t.ID))
}

func (s *Service) validateFollowTaskTarget(ctx context.Context, itemID, currentTodoID, taskID string, tl *assistantwire.TwinTaskLinkInput) error {
	if s.ensureTodosLoaded(ctx) != nil {
		return errSuggestion{"tasks are unavailable; cannot validate follow.task_id"}
	}
	t, ok := s.todoNow(taskID)
	if err := taskapp.ValidateFollowTaskTarget(ctx, s.store(), taskID, itemID, currentTodoID, ok, !ok || t.ItemType == db.ItemTypePersonal || t.isConcern() || isAskTodo(taskID), ok && (t.DoneAt != nil || t.Cancelled()), ok && t.InboxItem == itemID, tl); err != nil {
		return errSuggestion{err.Error()}
	}
	return nil
}

func (s *Service) waitInboxTaskTerminal() {
	s.inbox.deliveryWake.Stop()
	s.inbox.taskTerm.CloseAndWait()
}

func followTaskID(it *InboxItem) string {
	if it != nil && it.Follow != nil && it.Follow.TargetKind == assistantwire.FollowTargetTask {
		return string(it.Follow.TaskID)
	}
	return ""
}

const maxInboxTaskEventMarks = 32

func taskEventMark(it *InboxItem, taskID string) inboxTaskEventMark {
	m, _ := taskapp.FindTaskEventMark(it.TaskEventMarks, func(m inboxTaskEventMark) bool { return string(m.TaskID) == taskID })
	return m
}
func taskEventKey(it *InboxItem, taskID string) string { return taskEventMark(it, taskID).Key }
func setTaskEventKey(it *InboxItem, taskID assistantwire.TaskID, key string) {
	upsertTaskEventMark(it, taskID, key, nil)
}
func stampTaskEventWake(it *InboxItem, taskID assistantwire.TaskID, now time.Time) {
	t := now.UTC()
	upsertTaskEventMark(it, taskID, "", &t)
}
func upsertTaskEventMark(it *InboxItem, taskID assistantwire.TaskID, key string, wakeAt *time.Time) {
	it.TaskEventMarks = taskapp.UpsertTaskEventMark(it.TaskEventMarks, maxInboxTaskEventMarks,
		func(m inboxTaskEventMark) bool { return m.TaskID == taskID },
		func(prev *inboxTaskEventMark) inboxTaskEventMark {
			if prev != nil {
				key, wakeAt = taskapp.MergeTaskEventMark(prev.Key, prev.WakeAt, key, wakeAt)
			}
			return inboxTaskEventMark{TaskID: taskID, Key: key, WakeAt: wakeAt}
		})
}
func clearTaskEventKey(it *InboxItem, taskID assistantwire.TaskID) {
	it.TaskEventMarks = taskapp.DeleteTaskEventMark(it.TaskEventMarks, func(m inboxTaskEventMark) bool { return m.TaskID == taskID })
}
func hasDeferredTaskEvent(it *InboxItem, taskID string) bool {
	return it.Agent != nil && slices.ContainsFunc(it.Agent.Pending, func(n inboxNote) bool {
		return n.Deferred && n.Name == prompts.NoteTaskEvent && string(n.TaskID) == taskID
	})
}
func addTaskChainEntry(b *inboxBook, it *InboxItem, kind, via string, now time.Time, san inboxfollowadapt.Record, link *InboxChainLink) {
	text := i18n.T(b.userLang(), san.ChainKey)
	if n := len(it.Chain); n > 0 {
		if e := it.Chain[n-1]; e.Kind == kind && e.Text == text && e.Detail == san.ChainDetail && e.Link != nil && e.Link.Type == link.Type && e.Link.ID == link.ID {
			return
		}
	}
	b.chainAdd(it, InboxChainEntry{Kind: kind, At: now, Via: via, Text: text, Detail: san.ChainDetail, Link: link})
}

func todoHandoffRef(t Todo) taskapp.HandoffTaskRef {
	sup := ""
	if t.Supervision != nil {
		sup = t.Supervision.Supervisor
	}
	eligible := !t.Cancelled() && t.ItemType != db.ItemTypePersonal && !t.isConcern() && !isAskTodo(t.ID)
	return taskapp.NewHandoffTaskRef(t.ID, t.Title, t.DoneAt == nil, eligible, t.Origin, sup)
}

func (s *Service) resolveAndPersistHandoffTask(
	ctx context.Context, itemID, hintedTodoID string, isAgent bool, to SessionRef, sess *proto.Session,
	src, title, rawURL string, prov assistantwire.ExternalProvider, now time.Time,
) (string, string) {
	if s.ensureTodosLoaded(ctx) != nil {
		return "", ""
	}
	cfg, sid := s.settings(ctx), strings.TrimSpace(to.SessionID)
	shared := sid == "" || sid == cfg.Main || sid == cfg.BackgroundSupervisor || slices.Contains(cfg.Leaders, sid) ||
		!isAgent && sess != nil && (spaceOf(*sess) != "" || sess.Origin == OriginInbox)
	var all []taskapp.HandoffTaskRef
	if !shared && hintedTodoID == "" && !isAgent {
		s.todos.mu.RLock()
		all = taskapp.CollectMapValues(s.todos.todos, func(_ string, t *Todo) (taskapp.HandoffTaskRef, bool) { return todoHandoffRef(*t), t.DoneAt == nil })
		s.todos.mu.RUnlock()
	}
	var checkLiveShared func() bool
	if !isAgent && hintedTodoID == "" && sess == nil {
		checkLiveShared = func() bool {
			live, ok := s.session(ctx, to.MachineID, sid)
			return ok && (spaceOf(live) != "" || live.Origin == OriginInbox)
		}
	}
	lookupSession := func() (taskapp.HandoffTaskRef, bool) {
		for _, mid := range []string{to.MachineID, s.canonical(to.MachineID)} {
			if t, ok := s.taskOf(ctx, mid, sid); ok {
				return todoHandoffRef(t), true
			}
		}
		return taskapp.HandoffTaskRef{}, false
	}
	return taskapp.ResolveAndPersistHandoffTask(ctx, s.store(), s.logf, itemID, hintedTodoID, isAgent, sid, shared,
		func(id string) (taskapp.HandoffTaskRef, bool) { t, ok := s.todoNow(id); return todoHandoffRef(t), ok },
		lookupSession, all, checkLiveShared, src, title, rawURL, prov, now)
}

// applyHandoffTaskFollowLocked mirrors Agent.TodoID and registers follow(task) for a confirmed task handoff. Under b.mu.
func (b *inboxBook) applyHandoffTaskFollowLocked(it *InboxItem, todoID, taskTitle string, now time.Time, markDone bool) {
	if it == nil || todoID == "" {
		return
	}
	if it.Agent == nil {
		it.Agent = &InboxAgent{State: AgentSkipped}
	}
	it.Agent.TodoID, it.Agent.TaskMatchOf, it.Agent.TaskMatchHigh = todoID, "", false
	b.listMemo.forget(it.ID)
	if !it.open() || markDone {
		return
	}
	sameFollow, curWho, curNext := followTaskID(it) == todoID, "", ""
	if sameFollow {
		curWho, curNext = it.Follow.Who, it.Follow.Next
	}
	if rec, err := taskapp.HandoffTaskFollowPlan(todoID, taskTitle, sameFollow, curWho, curNext, now); err == nil {
		at := rec.CheckAt
		it.Follow = &InboxFollow{Who: rec.Who, Next: rec.Next, CheckAt: &at, TargetKind: rec.TargetKind, TaskID: rec.TaskID}
	}
	inFlight := it.Handling != nil && (it.Handling.State == HandlingLooking || it.Handling.State == HandlingAgent) ||
		it.Agent != nil && (it.Agent.Wake || it.Handling == nil && (it.Agent.State == AgentRunning || it.Agent.State == AgentQueued))
	if currentSuggestion(it) == nil {
		if inFlight {
			it.Agent.Back = HandlingWaiting
		} else {
			if it.Agent.SessionID == "" {
				it.Agent.Of = it.Last
			}
			b.setHandling(it, HandlingWaiting, "", now)
		}
	}
}

func (b *inboxBook) queueTaskEventWakeLocked(it *InboxItem, n inboxNote, now time.Time) bool {
	if it.Agent == nil {
		return false
	}
	next, coalesced, rejected := taskapp.QueueDeferredTaskEventNote(it.Agent.Pending, n,
		func(cur inboxNote) bool {
			return cur.Deferred && cur.Name == prompts.NoteTaskEvent && cur.TaskID == n.TaskID
		},
		taskapp.IsTaskProgressToken(n.Text),
		func(cur inboxNote) bool { return taskapp.IsTaskProgressToken(cur.Text) },
		func(x inboxNote) inboxNote { x.Deferred = true; return x })
	if rejected {
		return false
	}
	if coalesced {
		it.Agent.Pending = next
		if it.Agent.DeferredAt == nil {
			t := now.UTC()
			it.Agent.DeferredAt = &t
		}
		return true
	}
	b.queueInboxWake(it, n, false, now)
	return true
}
func dropDeferredTaskProgressLocked(it *InboxItem, taskID assistantwire.TaskID) {
	if a := it.Agent; a != nil {
		var hasDef bool
		a.Pending, hasDef = taskapp.DropDeferredTaskProgressNotes(a.Pending,
			func(n inboxNote) bool {
				return n.Deferred && n.Name == prompts.NoteTaskEvent && n.TaskID == taskID && taskapp.IsTaskProgressToken(n.Text)
			},
			func(n inboxNote) bool { return n.Deferred })
		if !hasDef {
			a.DeferredAt = nil
		}
	}
}

func (s *Service) notifyInboxTaskTerminal(ev taskapp.TerminalEvent) { s.notifyInboxTaskEvent(ev) }
func (s *Service) notifyInboxTaskProgress(ev taskapp.TerminalEvent) { s.notifyInboxTaskEvent(ev) }

func (s *Service) notifyInboxTaskEvent(ev taskapp.TerminalEvent) {
	if s.stopping.Load() || !ev.Valid() {
		return
	}
	s.inbox.taskTerm.Enqueue(ev, func(next taskapp.TerminalEvent) {
		ctx, cancel := context.WithTimeout(s.runCtx(), 30*time.Second)
		defer cancel()
		switch {
		case next.IsProgress():
			s.reconcileInboxTaskProgress(ctx, next)
		case next.IsRecovery():
			reconcileInboxTaskRecovery(ctx, s, next)
		default:
			s.reconcileInboxTaskTerminal(ctx, next)
		}
	})
}

func taskFollowMeta(t Todo) (supState string, hasOwnerWait bool, waitOn assistantwire.WaitKind, eligible, observed bool) {
	if t.Supervision != nil {
		supState, hasOwnerWait = t.Supervision.State, t.Supervision.Waits != nil
	}
	if t.WaitState != nil {
		waitOn = t.WaitState.WaitingOn
	}
	return supState, hasOwnerWait, waitOn, !t.Cancelled() && t.ItemType != db.ItemTypePersonal && !t.isConcern() && !isAskTodo(t.ID), isObservedRuntimeWait(t, t.WaitState, t.runtimeObservedWait)
}

func loadTodoForTaskEvent(ctx context.Context, s *Service, taskID string) (Todo, bool) {
	if s.stopping.Load() || s.ensureTodosLoaded(ctx) != nil {
		return Todo{}, false
	}
	t, ok := s.todoNow(taskID)
	if !ok {
		return Todo{}, false
	}
	s.inbox.init()
	return t, s.inbox.loaded.Load() || s.inboxDB() == nil || s.inboxReady(ctx) == nil
}

func inboxItemVisExcludedLocked(b *inboxBook, it *InboxItem, visCfg *assistantwire.InboxVisibilityConfig, providerAllowed map[string]bool) bool {
	return it.VisibilityExcluded || providerAllowed != nil && !providerAllowed[it.Source] || inboxVisibilityWithMembersExcludedLocked(b, it, visCfg)
}

func (s *Service) reconcileInboxTaskProgress(ctx context.Context, ev taskapp.TerminalEvent) {
	t, ok := loadTodoForTaskEvent(ctx, s, ev.TaskID())
	supState, _, waitOn, eligible, observed := taskFollowMeta(t)
	if !ok || !taskapp.TaskStillMatchesProgress(ev.ProgressKind(), t.DoneAt == nil, eligible, supState, t.runtimeBlock != nil, waitOn, observed) {
		return
	}
	s.inbox.mu.Lock()
	extra := taskapp.CollectMapValues(s.inbox.items, func(_ string, it *InboxItem) (string, bool) {
		return it.ID, it != nil && it.open() && it.Handling != nil && it.Handling.State == HandlingWaiting && followTaskID(it) == t.ID
	})
	s.inbox.mu.Unlock()
	if len(extra) > 0 {
		taskapp.ReconcileTaskProgress(ctx, s.store(), s.logf, ev, extra, func(ev taskapp.TerminalEvent, san inboxfollowadapt.Record, ids []string) {
			s.applyInboxTaskEvent(ctx, ev, t, san, ids, nil, true)
		})
	}
}

func (s *Service) unresolvedTasksForTerminal(excludeTaskID string) (func(string) bool, map[string][]string) {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	return taskapp.IndexUnresolvedTasks(slices.Collect(maps.Values(s.todos.todos)), excludeTaskID, func(t *Todo) (string, string, bool) {
		return t.ID, t.InboxItem, t.ItemType != db.ItemTypePersonal && !t.isConcern() && !isAskTodo(t.ID) && t.DoneAt == nil && !t.Cancelled()
	})
}

func (s *Service) reconcileInboxTaskTerminal(ctx context.Context, ev taskapp.TerminalEvent) {
	t, ok := loadTodoForTaskEvent(ctx, s, ev.TaskID())
	if ev = todoTerminalEvent(t); !ok || !ev.Valid() {
		return
	}
	var extra []string
	hasOpen := false
	s.inbox.mu.Lock()
	for _, it := range s.inbox.items {
		if it != nil && it.open() {
			hasOpen = true
			if it.Agent != nil && it.Agent.TodoID == t.ID || followTaskID(it) == t.ID {
				extra = append(extra, it.ID)
			}
		}
	}
	s.inbox.mu.Unlock()
	if hasOpen {
		unresFn, backlinks := s.unresolvedTasksForTerminal(t.ID)
		taskapp.ReconcileTaskTerminal(ctx, s.store(), s.inboxTodoLinkReader(), s.logf, ev, extra, unresFn, backlinks, func(ev taskapp.TerminalEvent, san inboxfollowadapt.Record, ids []string, otherOpen map[string]bool) {
			s.applyInboxTaskEvent(ctx, ev, t, san, ids, otherOpen, true)
		})
	}
}

// fileTaskDone reconciles open Inbox items confirmed to terminal tasks on every handPass.
func (s *Service) fileTaskDone(ctx context.Context, items []*InboxItem) {
	s.inbox.taskTerm.Wait()
	s.inbox.init()
	var openIDs []string
	var extraPairs [][2]string
	s.inbox.mu.Lock()
	for _, it := range s.inbox.items {
		if it != nil && it.open() {
			openIDs = append(openIDs, it.ID)
			if tid := followTaskID(it); tid != "" {
				extraPairs = append(extraPairs, [2]string{tid, it.ID})
			}
		}
	}
	extraPairs = append(extraPairs, taskapp.CollectMapped(items, func(it *InboxItem) ([2]string, bool) {
		if it != nil && it.open() && it.Agent != nil && it.Agent.TodoID != "" {
			return [2]string{it.Agent.TodoID, it.ID}, true
		}
		return [2]string{}, false
	})...)
	s.inbox.mu.Unlock()
	terminal, events := map[string]Todo{}, map[string]taskapp.TerminalEvent{}
	s.todos.mu.RLock()
	for _, task := range s.todos.todos {
		if ev := todoTerminalEvent(*task); ev.Valid() {
			terminal[task.ID], events[task.ID] = formatOwnedTodo(copyTodoLocked(task)), ev
		}
	}
	s.todos.mu.RUnlock()
	taskapp.ReconcileAllTerminalTasks(ctx, s.store(), s.inboxTodoLinkReader(), s.logf, openIDs, extraPairs, events, s.unresolvedTasksForTerminal,
		func(ev taskapp.TerminalEvent, san inboxfollowadapt.Record, ids []string, otherOpen map[string]bool) {
			s.applyInboxTaskEvent(ctx, ev, terminal[ev.TaskID()], san, ids, otherOpen, false)
		})
}

func (s *Service) applyInboxTaskEvent(ctx context.Context, ev taskapp.TerminalEvent, t Todo, san inboxfollowadapt.Record, candidateIDs []string, otherOpen map[string]bool, deliverNow bool) {
	fullCfg, cfgErr := s.inboxConfigFresh(ctx)
	if cfgErr != nil {
		return
	}
	b, followAcceptedPRs := &s.inbox, !ev.IsProgress() && s.inboxSignalsOn(ctx)
	visCfg, agentCfg, policy := fullCfg.Visibility, fullCfg.Agent, compileReplyPolicy(fullCfg.ReplyPolicy)
	providerAllowed := s.inboxVisibilityProviders(visCfg)
	modelAllowed, modelCheckErr, checkVis := map[string]bool{}, map[string]bool{}, []*InboxItem(nil)
	if agentCfg.Enabled {
		b.mu.Lock()
		checkVis = taskapp.CollectMapped(candidateIDs, func(id string) (*InboxItem, bool) {
			it := b.items[id]
			return it, it != nil && it.open() && it.Agent != nil && it.Agent.SessionID != ""
		})
		b.mu.Unlock()
	}
	for _, it := range checkVis {
		if ok, vErr := s.inboxVisibilityModelAllowed(ctx, it); vErr != nil {
			modelCheckErr[it.ID] = true
		} else {
			modelAllowed[it.ID] = ok
		}
	}
	now, link := time.Now().UTC(), &InboxChainLink{Type: LinkTodo, ID: t.ID}
	writes, wakePending, freshWakes, ready := []*inboxWrite(nil), []*inboxWrite(nil), map[*InboxItem]bool{}, []*InboxItem(nil)
	b.mu.Lock()
	for _, id := range candidateIDs {
		it := b.items[id]
		if it == nil {
			continue
		}
		visExcluded := inboxItemVisExcludedLocked(b, it, visCfg, providerAllowed)
		inFlight := modelCheckErr[id] || it.Handling != nil && (it.Handling.State == HandlingLooking || it.Handling.State == HandlingAgent) || it.Agent != nil && (it.Agent.Wake || it.Handling == nil && it.Agent.State == AgentRunning)
		hasSession := it.Agent != nil && it.Agent.SessionID != ""
		var compiledErr error
		if policy.appliesToItem(it) {
			compiledErr = policy.allowsOwnerDraft(it.ReplyPolicy, replyPolicyContentVersion(it))
		}
		policyPending := replyPolicyQueuePending(it, fullCfg.ReplyPolicy) || errors.Is(compiledErr, errReplyPolicyMissingSnapshot) || errors.Is(compiledErr, errReplyPolicyStaleSnapshot)
		replyAllowed := !policyPending && !replyPolicyQueueBlocked(it, fullCfg.ReplyPolicy) && compiledErr == nil
		mark := taskEventMark(it, t.ID)
		lastKey, hasDeferred := mark.Key, hasDeferredTaskEvent(it, t.ID)
		if !agentCfg.Enabled && hasDeferred {
			lastKey = ""
		}
		twinReady, twinPending := hasSession && agentCfg.Enabled && modelAllowed[id] && replyAllowed, hasSession && agentCfg.Enabled && modelAllowed[id] && policyPending
		canReply := itemOffers(it).CanReply == assistantwire.InboxOfferedTrue
		var archive, wake, surfaceDue, surfaceAsk, chainOnly bool
		if ev.IsProgress() {
			var f InboxFollow
			if it.Follow != nil {
				f = *it.Follow
			}
			wake, surfaceDue, surfaceAsk, chainOnly = taskapp.DecideItemProgress(ev, it.open(), visExcluded, it.externallyRouted(), it.Handling != nil && it.Handling.State == HandlingWaiting, currentSuggestion(it) != nil, inFlight, canReply, it.Follow != nil, f.TargetKind, f.TaskID, f.Next, f.Checks, hasSession, twinReady, twinPending, lastKey, mark.WakeAt, now, hasDeferred)
		} else {
			var chk inboxfollowadapt.TaskTerminalCheck
			chk.Event(ev.EventKind(), assistantwire.TaskID(t.ID), instant.At(ev.EventAt()))
			chk.Item(it.open(), visExcluded, it.externallyRouted(), currentSuggestion(it) != nil, otherOpen[id], ev.IsDone() && followAcceptedPRs && acceptedPRFeedback(t, inboxOpenPR(it)), inFlight)
			chk.Reply(canReply, it.Kind, it.Source, it.Tier, it.Lark != nil && it.Lark.AtMe, it.RepliedOf != "" && it.RepliedOf == it.Last || ownSend(it, ""))
			if it.Follow != nil {
				chk.Follow(it.Follow.TargetKind, it.Follow.TaskID, it.Follow.Next)
			}
			chk.Twin(hasSession, twinReady, twinPending)
			chk.Settlement(it.SettledOf, lastKey)
			chk.PersonalTask(ev.IsPersonal(), instant.At(it.UpdatedAt))
			dec := chk.Decide()
			archive, wake, surfaceDue = dec.IsArchiveDeterministic(), dec.IsWakeTwinOnce(), dec.IsSurfaceOwnerDue()
		}
		if !archive && !wake && !surfaceDue && !surfaceAsk && !chainOnly {
			continue
		}
		w := beginWrite(it)
		switch {
		case archive:
			it.Suggestion = nil
			if it.Agent != nil {
				it.Agent.Wake, it.Agent.Pending, it.Agent.DeferredAt, it.Agent.WakeSlot = false, nil, nil, false
			}
			if it.Handling != nil || hasSession {
				b.setHandling(it, HandlingDone, "", now)
			}
			if it.Follow != nil {
				it.Follow.CheckAt, it.Follow.Due = nil, false
			}
			it.done(now, doneByManager)
			b.chainAdd(it, InboxChainEntry{Kind: ChainDone, At: now, By: doneByManager, Text: i18n.T(b.userLang(), "assistant-inbox_chain.done_task"), Detail: san.ChainDetail, Link: link})
			it.SettledOf = "todo:" + t.ID
			setTaskEventKey(it, san.TaskID, san.DedupKey)
		case chainOnly:
			dropDeferredTaskProgressLocked(it, san.TaskID)
			addTaskChainEntry(b, it, ChainCheck, "", now, san, link)
			setTaskEventKey(it, san.TaskID, san.DedupKey)
		case wake:
			nextStep := ""
			if it.Follow != nil {
				nextStep = it.Follow.Next
			}
			if !b.queueTaskEventWakeLocked(it, inboxNote{Name: prompts.NoteTaskEvent, Text: san.EventKind, TaskID: san.TaskID, Who: san.Title, Next: nextStep, Context: san.Summary}, now) {
				continue
			}
			addTaskChainEntry(b, it, ChainCheck, "", now, san, link)
			setTaskEventKey(it, san.TaskID, san.DedupKey)
			freshWakes[it], wakePending = true, append(wakePending, w)
			continue
		case surfaceDue, surfaceAsk:
			if it.Agent != nil {
				it.Agent.Wake, it.Agent.Back = false, ""
				b.dropInboxWakes(it)
			}
			if it.Follow == nil {
				it.Follow = &InboxFollow{TargetKind: assistantwire.FollowTargetTask, TaskID: san.TaskID, Who: san.Who}
			}
			it.Follow.Due, it.Follow.CheckAt, it.Tier = surfaceDue, nil, TierAction
			if surfaceDue {
				it.Follow.Checks = 0
			}
			b.setHandling(it, HandlingDone, "", now)
			addTaskChainEntry(b, it, ChainCheck, "", now, san, link)
			setTaskEventKey(it, san.TaskID, san.DedupKey)
		}
		b.settle(w)
		writes = append(writes, w)
	}
	if len(freshWakes) > 0 {
		b.admitFreshInboxWakes(agentCfg, now, freshWakes)
	}
	for _, w := range wakePending {
		b.settle(w)
		writes = append(writes, w)
		if w.it.Agent != nil && w.it.Agent.Wake {
			ready = append(ready, w.it)
		}
	}
	b.mu.Unlock()
	if len(writes) > 0 {
		failed := s.saveWrites(ctx, writes, "its linked task update")
		for _, it := range ready {
			if deliverNow && !failed[it.ID] {
				s.deliverNotes(ctx, it)
			}
		}
	}
}

func followUpAskCandidatesLocked(b *inboxBook, onlyTaskID string) map[string][]taskapp.RecoveryCandidate {
	out := map[string][]taskapp.RecoveryCandidate{}
	for _, it := range b.items {
		tid := followTaskID(it)
		if tid == "" || onlyTaskID != "" && tid != onlyTaskID || !it.open() || it.Handling == nil || it.Handling.State != HandlingDone ||
			it.Follow.Checks < inboxFollowUpAskChecks || it.Follow.CheckAt != nil || hasPendingInboxSuggestion(it) {
			continue
		}
		out[tid] = append(out[tid], taskapp.NewRecoveryCandidate(it.ID, it.Agent != nil && it.Agent.TodoID == tid))
	}
	return out
}
func hasPendingInboxSuggestion(it *InboxItem) bool {
	return it.Suggestion != nil || currentSuggestion(it) != nil || it.Agent != nil && it.Agent.State == AgentDrafted
}
func taskAgentsForRecovery(ctx context.Context, s *Service, t Todo, lists machineSessions) ([]proto.Session, bool) {
	agents := s.taskAgentsIn(ctx, t, lists)
	for _, a := range t.Agents {
		if a.active() && lists[a.MachineID].err != nil {
			return agents, true
		}
		if a.active() && s.devs != nil {
			if d, ok := s.devs.Summary(a.MachineID); !ok || !d.Reachable {
				return agents, true
			}
		}
	}
	return agents, false
}
func taskRecoverySnapshot(t Todo, agents []proto.Session, readFailed bool) taskapp.TaskRecoverySnapshot {
	supState, hasOwnerWait, waitOn, eligible, observed := taskFollowMeta(t)
	var delAt, extAt, progAt time.Time
	if t.Delivery != nil {
		delAt = t.Delivery.At
	}
	if t.ExternalRun != nil {
		extAt = t.ExternalRun.UpdatedAt
	}
	snap := taskapp.NewTaskRecoverySnapshot(t.DoneAt == nil && !t.Cancelled(), eligible, t.StartError, t.WaitingKind).
		WithRuntime(t.Phase, waitOn, observed, t.runtimeBlock != nil, t.runtimeAt).WithDurableTimes(t.ReopenedAt, t.RestoredAt, delAt, extAt)
	expect := 0
	if v := t.Supervision; v != nil {
		expect = v.ExpectMinutes
		if v.Progress != nil {
			progAt = v.Progress.At
		}
		snap = snap.WithSupervision(supState, hasOwnerWait, v.PendingSince, v.FollowedUpAt, progAt, taskapp.CollectMapped(v.Reviews, func(r TaskReview) (time.Time, bool) { return taskapp.MaxTime(r.At, r.OwnerResponseAt), true }))
	}
	return snap.WithAgents(taskapp.CollectMapped(t.Agents, func(a TodoAgent) (time.Time, bool) {
		return a.LinkedAt, a.active() && a.StartError == ""
	}), agents, readFailed, stallAfter(expect))
}
func reconcileInboxTaskRecovery(ctx context.Context, s *Service, ev taskapp.TerminalEvent) {
	t, ok := loadTodoForTaskEvent(ctx, s, ev.TaskID())
	supState, hasOwnerWait, waitOn, eligible, observed := taskFollowMeta(t)
	if !ok || !taskapp.TaskIsHealthyForFollow(t.DoneAt == nil && !t.Cancelled(), eligible, t.StartError, supState, hasOwnerWait, t.runtimeBlock != nil, t.WaitingKind, waitOn, observed) {
		return
	}
	s.inbox.mu.Lock()
	cands := followUpAskCandidatesLocked(&s.inbox, t.ID)[t.ID]
	s.inbox.mu.Unlock()
	if len(cands) == 0 {
		return
	}
	if agents, readFailed := taskAgentsForRecovery(ctx, s, t, machineSessions{}); !taskapp.AgentsHealthyForRecovery(agents, readFailed, waitOn, observed) {
		return
	}
	if fullCfg, err := s.inboxConfigFresh(ctx); err == nil {
		visCfg, providerAllowed := fullCfg.Visibility, s.inboxVisibilityProviders(fullCfg.Visibility)
		taskapp.ReconcileTaskRecovery(ctx, s.store(), ev, true, cands, func(ev taskapp.TerminalEvent, san inboxfollowadapt.Record, ids []string) {
			applyInboxTaskRecovery(ctx, s, t.ID, san, visCfg, providerAllowed, ids, true, false, ev.EventAt())
		})
	}
}
func healFollowUpAskTasks(ctx context.Context, s *Service, visCfg *assistantwire.InboxVisibilityConfig, providerAllowed map[string]bool) {
	s.inbox.init()
	s.inbox.mu.Lock()
	byTask := followUpAskCandidatesLocked(&s.inbox, "")
	s.inbox.mu.Unlock()
	if len(byTask) == 0 {
		return
	}
	now, sessions := time.Now().UTC(), machineSessions{}
	taskapp.ReconcileFollowUpAskTasks(ctx, s.store(), byTask, now, func(taskID string) (string, string, taskapp.TaskRecoverySnapshot, bool) {
		t, ok := s.todoNow(taskID)
		if !ok {
			return "", "", taskapp.TaskRecoverySnapshot{}, false
		}
		agents, readFailed := taskAgentsForRecovery(ctx, s, t, sessions)
		return t.Title, t.InboxItem, taskRecoverySnapshot(t, agents, readFailed), true
	}, func(taskID string, san inboxfollowadapt.Record, ids []string, active bool, progressAt time.Time) {
		applyInboxTaskRecovery(ctx, s, taskID, san, visCfg, providerAllowed, ids, false, active, progressAt)
	})
}
func applyInboxTaskRecovery(ctx context.Context, s *Service, taskID string, san inboxfollowadapt.Record, visCfg *assistantwire.InboxVisibilityConfig, providerAllowed map[string]bool, candidateIDs []string, realtimeEdge, activelyAdvancing bool, progressAt time.Time) {
	b, now, link, writes := &s.inbox, time.Now().UTC(), &InboxChainLink{Type: LinkTodo, ID: taskID}, []*inboxWrite(nil)
	b.mu.Lock()
	for _, id := range candidateIDs {
		it := b.items[id]
		if it == nil || it.Follow == nil || it.Handling == nil {
			continue
		}
		inFlight := it.Agent != nil && (it.Agent.Wake || it.Agent.DeferredAt != nil || inboxConversationRunning(it) || it.Agent.State == AgentQueued || it.Agent.State == AgentRunning)
		hasUnread := it.Agent != nil && (it.Agent.SessionID != "" || it.Agent.Of != "") && it.Agent.Of != it.Last
		if !taskapp.ShouldSelfHealItem(taskID, it.open(), inboxItemVisExcludedLocked(b, it, visCfg, providerAllowed), it.externallyRouted(), it.Tier, hasPendingInboxSuggestion(it), it.Handling.State == HandlingDone, inFlight, hasUnread, it.Handling.Since, it.Follow.TargetKind, it.Follow.TaskID, it.Follow.Checks, it.Follow.CheckAt != nil, realtimeEdge, activelyAdvancing, progressAt) {
			continue
		}
		w := beginWrite(it)
		at := inboxfollowadapt.DefaultFollow(assistantwire.FollowTargetTask, instant.At(now)).CheckAt
		it.Follow.Checks, it.Follow.Due, it.Follow.CheckAt = 0, false, &at
		if it.Agent != nil {
			it.Agent.Wake, it.Agent.Back = false, ""
			if it.Agent.SessionID == "" {
				it.Agent.Of = it.Last
			}
		}
		b.setHandling(it, HandlingWaiting, "", now)
		clearTaskEventKey(it, assistantwire.TaskID(taskID))
		addTaskChainEntry(b, it, ChainWaiting, ViaAssistant, now, san, link)
		b.settle(w)
		writes = append(writes, w)
	}
	b.mu.Unlock()
	s.saveWrites(ctx, writes, "its linked task recovery")
}

// matchInboxTaskURL finds a unique deterministic URL/repository task match for one open item.
func (s *Service) matchInboxTaskURL(ctx context.Context, target *InboxItem) string {
	s.todos.mu.RLock()
	tasks := taskapp.CollectMapValues(s.todos.todos, func(_ string, t *Todo) (Todo, bool) {
		if t.Cancelled() || t.DoneAt != nil || isAskTodo(t.ID) {
			return Todo{}, false
		}
		return copyTodoLocked(t), true
	})
	s.todos.mu.RUnlock()
	if len(tasks) == 0 {
		return ""
	}
	idx := taskapp.NewInboxTaskIndex()
	repos := s.loadOpenTodoRepositories(ctx, taskapp.CollectMapped(tasks, func(t Todo) (string, bool) { return t.ID, true }))
	for _, t := range tasks {
		idx.Add(matchTaskOf(t), repos[t.ID])
	}
	s.inbox.mu.Lock()
	closes, item := s.inbox.inboxClosesIndexLocked(func(it *InboxItem) bool { return it.VisibilityExcluded }), inboxTaskLinkInputsOf(target).MatchItem()
	s.inbox.mu.Unlock()
	return idx.Match(item, closes)
}

func inboxTaskTermHandover(s *Service) (func(context.Context) (int, []byte, error), func(context.Context, int, []byte) error) {
	return s.inbox.taskTerm.HandoverSnapshot, s.inbox.taskTerm.HandoverRestore
}

func inboxReplayRestoredTaskEvents(s *Service) {
	s.inbox.taskTerm.ReplayRestored(s.notifyInboxTaskEvent)
}
