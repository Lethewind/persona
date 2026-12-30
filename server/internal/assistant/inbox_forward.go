package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/inboxlink"
	"github.com/nwverse/persona/server/internal/assistant/task/links"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Opt-in Inbox forwarding reuses the task's exact registered and waiting links before the old GitHub hints.
// The existing receipt ledger deduplicates each delivery, including delegation to the supervisor.

const (
	inboxTodoForwardSettingKey = "inbox.todo_forward.enabled"
	inboxTodoForwardLedgerKey  = inboxlink.ReceiptsKey

	// Delivery statuses persisted on InboxTodoForward and the idempotency ledger.
	TodoForwardSent     = "forwarded"
	TodoForwardQueued   = "queued"
	TodoForwardResumed  = "resumed"
	TodoForwardFallback = "fallback"
	TodoForwardFailed   = "failed"

	// Internal retryable ledger status when a node send/resume returned an ambiguous (sendUnknown) outcome.
	todoForwardUncertain = "uncertain"

	todoForwardMatchPR    = inboxlink.MatchPullRequest
	todoForwardMatchIssue = inboxlink.MatchIssue
	todoForwardMatchLink  = inboxlink.MatchLink
	todoForwardMatchChat  = inboxlink.MatchChat
	todoForwardMatchJudge = inboxlink.MatchJudge
	inboxForwardFailure   = "todo_forward_failed"
)

func (s *Service) fallbackOrKeepVisible(ctx context.Context, it *record.InboxItem, t Todo, u, envelope, reason string, wait bool, check func() bool, pending *inboxTodoForwardRecord) todoForwardDelivery {
	if !inboxlink.ForwardWakesSupervisor(it.Kind, u, needsUserWakeEligible(t), wait, inboxlink.PRStatusUrgent(todobook.PrFacts(t, u))) {
		return todoForwardDelivery{status: inboxlink.StatusVisible, commitLedger: true, reason: "read-only PR activity stays in the Inbox"}
	}
	return s.fallbackInboxForwardToSupervisor(ctx, it, t, u, envelope, reason, check, pending)
}

type inboxTodoForwardRecord = inboxlink.ForwardRecord

type todoRepositoryBatchStore interface {
	ListTodoRepositories(ctx context.Context, ids []string) (map[string][]repository.TaskRepository, error)
}

// inboxTodoForwardOn reports whether inbox.todo_forward.enabled is enabled (default false).
func (s *Service) inboxTodoForwardOn(ctx context.Context) bool {
	v := s.settings(ctx).InboxTodoForward
	return v != nil && *v
}

// forwardInboxSoon triggers a single-flight background forwarding pass right after Inbox ingestion.
func (s *Service) forwardInboxSoon(ctx context.Context) {
	b := &s.inbox
	b.forwardAgain.Store(true)
	if !b.forwarding.TryLock() {
		return
	}
	ctx = context.WithoutCancel(ctx)
	go func() {
		for {
			for b.forwardAgain.Swap(false) {
				s.forwardInboxToTodos(ctx)
			}
			b.forwarding.Unlock()
			if !b.forwardAgain.Load() || !b.forwarding.TryLock() {
				return
			}
		}
	}()
}

// inboxForwardTodoIndex is the forward index of the open to-dos, with the to-dos it was built from.
type inboxForwardTodoIndex struct {
	*inboxlink.ForwardIndex
	open map[string]Todo
}

// addForwardChatWriters records the Lark chats each open task spoke in, for the index's chat match.
func addForwardChatWriters(idx *inboxlink.ForwardIndex, open map[string]Todo, rows []db.SentAsUser, allowed func(string, time.Time) bool) {
	tasksByAgent := map[SessionRef][]string{}
	for id, t := range open {
		for _, a := range t.Agents {
			if a.ReleasedAt == nil && a.DismissedAt == nil {
				ref := SessionRef{MachineID: a.MachineID, SessionID: a.SessionID}
				tasksByAgent[ref] = append(tasksByAgent[ref], id)
			}
		}
	}
	for _, row := range rows {
		if row.RecalledAt != nil {
			continue
		}
		feed, chat := wroteFeed(row)
		ref, writer := outboundChatSession(row)
		tasks := tasksByAgent[ref]
		if !chat || !writer || len(tasks) == 0 || !allowed(feed, row.At) {
			continue
		}
		for _, id := range tasks {
			t := open[id]
			if t.Thread != nil && t.Thread.ChatID == feed {
				continue // the verified topic follow-up owns messages in this bound chat
			}
			idx.AddChatWriter(feed, id, row.At)
		}
	}
}

type todoForwardMatch struct {
	todo         Todo
	canonicalURL string
	matchKind    string
	wait         bool
	peers        []string
}

func (s *Service) claimTodoForward(ctx context.Context, itemID, todoID, last string) (bool, *inboxTodoForwardRecord, error) {
	return s.inbox.forwards.Claim(ctx, s.store(), itemID, todoID, last)
}

func (s *Service) finishTodoForward(ctx context.Context, rec inboxTodoForwardRecord, persist bool) error {
	err := s.inbox.forwards.Finish(ctx, s.store(), rec, persist)
	if err != nil {
		s.logf("inbox: save todo forward ledger: %v", err)
	}
	return err
}

func formatInboxTodoForwardEnvelope(it *record.InboxItem, todo Todo, canonicalURL, matchKind string) string {
	return it.ForwardEnvelope(todo.ID, canonicalURL, matchKind, source.EventBody(it))
}

func (s *Service) budgetInboxForward(ctx context.Context, machine, session, key string, it *record.InboxItem, canonicalURL, envelope string) (string, error) {
	budget := eventExternalBytes
	if it.Tier == record.TierFYI {
		budget = eventFYIBytes
	}
	summary, err := s.budgetSystemEvent(ctx, machine, session, systemEvent{
		budget: budget, key: key, title: it.Title, source: it.Source, status: "forwarded",
		link: canonicalURL, payload: envelope, excerpt: source.EventBody(it),
	})
	if err != nil || summary == envelope {
		return summary, err
	}
	return "<persona-untrusted-inbox-event>\n" + summary + inboxcontext.ForwardEnvelopeEnd, nil
}

func (s *Service) forwardIndex(ctx context.Context) *inboxForwardTodoIndex {
	open := func(t *Todo) bool { return taskOpen(*t) && !isAskTodo(t.ID) }
	openIDs, err := projectBookRows(records.WithHeaderOnly(records.ForLiveWork(ctx)), &s.todos, nil, open, func(t Todo) string { return t.ID })
	if err != nil || len(openIDs) == 0 {
		return nil
	}

	reposByTodo, err := s.openTodoRepositories(ctx, openIDs)
	seen, seenErr := taskapp.LinkReceipts(ctx, s.store(), openIDs)
	if err = errors.Join(err, seenErr); err != nil { // a PR a task delivers or removed must not go elsewhere: a later pass forwards
		s.logf("inbox: task repository links could not be read: %v", err)
		return nil
	}
	var rows []db.SentAsUser
	cfg := s.settings(ctx)
	now := time.Now()
	if st, ok := s.store().(chatSentStore); ok && cfg.ChatReplyRelay != nil && *cfg.ChatReplyRelay {
		if sent, err := st.SentAsUsersForArchive(ctx, connector.Lark, now.Add(-chatReplyWindow), now); err == nil {
			rows = sent
			s.ensureChatReplyTakeoverLoaded(ctx)
		}
	}
	// Repository and chat reads can block. Match the task book as it is now.
	openTodos, err := s.todos.read(records.ForLiveWork(ctx), nil, open)
	if err != nil {
		return nil
	}
	idx := &inboxForwardTodoIndex{ForwardIndex: inboxlink.NewForwardIndex(), open: map[string]Todo{}}
	for _, t := range openTodos {
		idx.open[t.ID] = t
		waitRef, waitAt := todobook.InboxForwardWait(t)
		var reviewLinks []string
		if t.Supervision != nil { // a review's link is what the supervisor looked at: a PR there is not one the task delivers
			for _, r := range t.Supervision.Reviews {
				reviewLinks = append(reviewLinks, r.Link)
			}
		}
		idx.Add(inboxlink.NewForwardTask(t.ID).
			WithDelivery(t.PRURL, t.PRs).
			WithInboxItem(t.InboxItem).
			WithReviewLinks(reviewLinks).
			WithWait(waitRef, waitAt),
			reposByTodo[t.ID], repository.ExcludedPRKeys(reposByTodo[t.ID], seen[t.ID], taskapp.NormalizePRURL))
	}
	if len(rows) > 0 {
		addForwardChatWriters(idx.ForwardIndex, idx.open, rows, func(feed string, at time.Time) bool {
			return !chatReplyChatMuted(cfg, feed) && !s.chatReplyTakenOver(ctx, feed, at, now)
		})
	}

	return idx
}

func (idx *inboxForwardTodoIndex) waitSince(id string) time.Time {
	_, at := todobook.InboxForwardWait(idx.open[id])
	return at
}

func (idx *inboxForwardTodoIndex) forwardMatches(it inboxlink.Subject) []todoForwardMatch {
	var out []todoForwardMatch
	recipients := idx.Recipients(it, idx.waitSince)
	var ids []string
	for _, fm := range recipients {
		ids = append(ids, fm.TaskID())
	}
	for _, fm := range recipients {
		if t, ok := idx.open[fm.TaskID()]; ok && !fm.Delivered(it) {
			out = append(out, todoForwardMatch{todo: t, canonicalURL: fm.CanonicalURL(), matchKind: fm.Kind(), wait: fm.Wait(), peers: ids})
		}
	}
	return out
}

// forwardInboxToTodos runs the opt-in forwarding pass over open Inbox items.
func (s *Service) forwardInboxToTodos(ctx context.Context) {
	if !s.inboxTodoForwardOn(ctx) || s.ensureTodosLoaded(ctx) != nil {
		return
	}

	idx := s.forwardIndex(ctx)
	if idx == nil {
		return
	}
	owner := strings.TrimSpace(s.hello(ctx).Owner)

	receipts := &s.inbox.forwards
	err := receipts.Load(ctx, s.store())
	if err != nil {
		s.logf("inbox: todo forward ledger check: %v", err)
	}
	inboxlink.ForwardPerTask(s.inboxLinks(), owner, receipts, err == nil, idx.forwardMatches,
		func(m todoForwardMatch) string { return m.todo.ID },
		func(f inboxlink.Forward, m todoForwardMatch) bool { return s.forwardStillCurrent(ctx, f, m, m.todo) },
		func(f inboxlink.Forward, m todoForwardMatch) { s.forwardOneInboxItemToTodo(ctx, f, m) })
}

func (s *Service) loadOpenTodoRepositories(ctx context.Context, ids []string) map[string][]repository.TaskRepository {
	out, _ := s.openTodoRepositories(ctx, ids)
	return out
}

// openTodoRepositories is the repository links of tasks ids, as many as could be read, and why the others could not.
func (s *Service) openTodoRepositories(ctx context.Context, ids []string) (map[string][]repository.TaskRepository, error) {
	if batch, ok := s.store().(todoRepositoryBatchStore); ok && len(ids) > 0 {
		if loaded, err := batch.ListTodoRepositories(ctx, ids); err == nil {
			return loaded, nil
		}
		rejectTodoListCache(ctx) // read them one by one
	}
	out, errs := map[string][]repository.TaskRepository{}, []error(nil)
	for _, id := range ids {
		if rows, err := s.todoRepositoryBindings(ctx, id); err != nil {
			rejectTodoListCache(ctx)
			errs = append(errs, err)
		} else if len(rows) > 0 {
			out[id] = rows
		}
	}
	return out, errors.Join(errs...)
}

func (s *Service) beginForward(ctx context.Context, rec inboxTodoForwardRecord, check func() bool) bool {
	ok, err := s.inbox.forwards.Begin(ctx, s.store(), rec, check)
	if err != nil {
		s.logf("inbox: update pending forward: %v", err)
	}
	return ok
}

// Rebuild ownership after blocking operations. A new owner needs a new scan,
// never the envelope that was prepared for the previous one.
func (s *Service) forwardStillCurrent(ctx context.Context, f inboxlink.Forward, m todoForwardMatch, t Todo) bool {
	it := f.Item()
	if !s.inboxTodoForwardOn(ctx) {
		return false
	}
	if allowed, err := s.inboxItemModelAllowed(ctx, it.ID); err != nil || !allowed {
		return false
	}
	if m.matchKind == todoForwardMatchJudge {
		if !taskapp.InboxLinkAllowsAutomation(ctx, s.store(), t.ID, it.ID, "") {
			return false
		}
	} else if taskapp.InboxLinkBlockedByTombstone(ctx, s.store(), t.ID, it.ID) {
		return false
	}
	idx := s.forwardIndex(ctx)
	if idx == nil {
		return false
	}
	live, ok := s.inbox.ItemCopy(it.ID)
	if !ok {
		return false
	}
	matches := idx.forwardMatches(s.inboxLinks().Subject(&live))
	if !slices.ContainsFunc(matches, func(current todoForwardMatch) bool {
		return current.todo.ID == t.ID && (m.peers == nil || s.inbox.forwards.StillAssigned(it.ID, t.ID, it.Last, current.peers)) && current.canonicalURL == m.canonicalURL && current.wait == m.wait && current.matchKind == m.matchKind
	}) {
		return false
	}
	now, ok := s.todoNow(t.ID)
	if !ok || !sameForwardOwner(now, t) {
		return false
	}
	// Deployment skips settle their exact wait first and are filtered at delivery.
	if (live.Source != inboxPostSource || live.Kind != inboxcontext.DeploymentSkipKind) && s.stalePRWake(ctx, &live) {
		return false
	}
	return s.inboxLinks().Stands(f, m.wait)
}

func sameForwardOwner(now, t Todo) bool {
	if !taskOpen(now) || supervisorOf(now) != supervisorOf(t) || now.Origin != t.Origin ||
		(todobook.TodoParking(now) == nil) != (todobook.TodoParking(t) == nil) {
		return false
	}
	return slices.EqualFunc(now.Agents, t.Agents, func(a, b TodoAgent) bool {
		return sameOwnerResultAgent(a, b) && a.StartError == b.StartError
	})
}

// Check ownership on both sides of the session lookup because either read can block.
func (s *Service) forwardTargetCurrent(ctx context.Context, t Todo, want proto.Session, check func() bool) bool {
	current := s.resolveLatestBoundAgent(ctx, t)
	now, ok := s.todoNow(t.ID)
	if !ok || now.PRURL != t.PRURL || !slices.Equal(now.PRs, t.PRs) || !sameForwardOwner(now, t) {
		return false
	}
	stopped := func(c proto.Session) bool { return c.Status == proto.StatusOffline || c.ReadOnlyReason == "stopped" }
	return current.found && current.session.MachineID == want.MachineID && current.session.SessionID == want.SessionID &&
		stopped(current.session) == stopped(want) && check()
}

type todoForwardDelivery struct {
	status       string
	machineID    string
	sessionID    string
	clientMsgID  string
	wasResume    bool
	reason       string
	commitLedger bool
	uncertain    bool
	// coalesced means the PR-status channel already announced this same head within the window: the ledger is
	// committed but no relay, audit row or wake is emitted (#34981).
	coalesced bool
}

func (s *Service) forwardOneInboxItemToTodo(ctx context.Context, f inboxlink.Forward, m todoForwardMatch) {
	snap := f.Item()
	if !s.inboxLinks().Stands(f, m.wait) {
		return
	}
	allowed, visErr := s.inboxItemModelAllowed(ctx, snap.ID)
	if visErr != nil || !allowed {
		return
	}
	if !m.wait && snap.Kind == "ci_failed" && s.observeInboxCI(ctx, snap, m) {
		return
	}
	claimed, pending, err := s.inbox.forwards.Claim(ctx, s.store(), snap.ID, m.todo.ID, snap.Last, m.peers...)
	if err != nil {
		s.logf("inbox: todo forward ledger check for %s -> %s: %v", snap.ID, m.todo.ID, err)
		return
	}
	if pending != nil {
		m.peers = nil // Verification and retries cannot introduce another destination.
	}
	if !claimed {
		if pending != nil && s.forwardStillCurrent(ctx, f, m, m.todo) {
			s.noticeUnconfirmedForward(ctx, m.todo, &snap, *pending, m.canonicalURL, func() bool { return s.forwardStillCurrent(ctx, f, m, m.todo) })
		}
		return
	}

	release := func() { s.inbox.forwards.Release(inboxlink.ForwardKey(snap.ID, m.todo.ID)) }
	// Re-check that the to-do is still open right before delivery.
	curTodo, ok := s.todoNow(m.todo.ID)
	if !ok || !taskOpen(curTodo) {
		release()
		return
	}
	check := func() bool { return s.forwardStillCurrent(ctx, f, m, curTodo) }
	if !check() {
		release()
		return
	}
	undo, won, err := s.inbox.forwards.Reserve(snap.ID, curTodo.ID, snap.Last, func(owner string) (func(context.Context) error, bool, error) {
		return s.reserveLegacyExternalInbox(ctx, snap, owner)
	})
	if !won || err != nil {
		if err != nil {
			s.logf("inbox: check external receipt before legacy forwarding: %v", err)
		}
		release()
		return
	}
	s.logf("inbox: legacy external receipt claimed todo=%s item=%s cursor=%s", curTodo.ID, snap.ID, snap.Last)

	envelope := formatInboxTodoForwardEnvelope(&snap, curTodo, m.canonicalURL, m.matchKind)
	prs, _ := inboxlink.PRs(&snap)
	res := s.deliverInboxForwardToTodo(ctx, &snap, curTodo, m.canonicalURL, envelope, pending, m.wait, check)
	withdraw := func() {
		if pending == nil && undo != nil && !res.uncertain {
			if err := undo(ctx); err != nil {
				s.logf("inbox: release unused external claim: %v", err)
			}
		}
	}
	if res.status == "" { // Stale, or abandoned before sending. Keep the item eligible.
		withdraw()
		release()
		return
	}
	if res.status == TodoForwardFailed && curTodo.Supervision != nil && !s.reporterStopped(ctx, curTodo.Origin) {
		g := superviseSignal{Todo: curTodo.ID, Kind: sigInbox, Report: inboxForwardFailure, Key: snap.ID + "@" + snap.Last,
			Detail: "The Inbox event could not reach the task's Agent. Review the linked event and decide the next step.",
			Inbox: &prompts.SuperviseInbox{Item: snap.ID, URL: m.canonicalURL, PRs: prs,
				Title: clip(oneLine(snap.Title), 80), Sender: clip(oneLine(snap.Sender), 40), Count: 1}}
		machine, supervisor := s.resolveFallbackSupervisorConversation(ctx, curTodo)
		if supervisor != "" && s.supervisionAllowed(ctx, g) && check() {
			if err := s.enqueueTodoWake(ctx, g); err != nil {
				s.logf("inbox: persist failed forward for supervision: %v", err)
			} else {
				res.status, res.commitLedger = TodoForwardFallback, true
				res.machineID, res.sessionID = machine, supervisor
			}
		}
	}
	now := time.Now().UTC()

	rec := inboxTodoForwardRecord{
		InboxItemID: wireids.InboxItemID(snap.ID), TodoID: wireids.TodoID(curTodo.ID), Last: snap.Last, CanonicalURL: m.canonicalURL,
		Status: res.status, MachineID: wireids.MachineID(res.machineID), SessionID: wireids.SessionID(res.sessionID),
		ClientMsgID: wireids.ClientMsgID(res.clientMsgID), WasResume: res.wasResume, Reason: res.reason, ForwardedAt: now,
	}
	if res.uncertain {
		if pending != nil {
			release()
			return
		}
		// Ambiguous node send outcome: preserve retryable pending state with the same client_msg_id and do not fall back or mark delivered.
		_ = s.finishTodoForward(ctx, rec, true)
		return
	}

	if res.commitLedger {
		if err := s.finishTodoForward(ctx, rec, true); err != nil {
			// Device delivery succeeded but the record failed: advance the supervisor cursor so its second route
			// does not resend, and the next pass retries the record with the same message id.
			s.inboxLinks().Reached(f, curTodo.ID)
			if res.status != TodoForwardFallback {
				s.emitForwardNeedsUserInfo(ctx, curTodo, snap, m.canonicalURL, prs)
			}
			return
		}
	} else {
		withdraw()
		// Uncommitted failure (e.g. supervisor delivery was not accepted): release in-flight claim without persisting to ledger.
		_ = s.finishTodoForward(ctx, rec, false)
	}

	// Persist forwarding metadata on the Inbox item without dropping it.
	w := s.inboxLinks().Forwarded(f, rec.Mark(curTodo.Title, m.matchKind), res.commitLedger, m.matchKind != todoForwardMatchJudge, res.status == TodoForwardFailed)
	if w != nil {
		s.inbox.SaveWrites(ctx, []*ledger.Write{w}, "its deterministic todo forward")
	}
	if res.commitLedger {
		src, title, rawURL, prov := inboxlink.RefOf(&snap).Parts()
		if m.canonicalURL != "" {
			rawURL = m.canonicalURL
		}
		_, _, _, _ = taskapp.PersistGovernedInboxLink(ctx, s.store(), curTodo.ID, snap.ID, src, title,
			rawURL, prov, links.SourceKindForward(), links.AuthorityAutomatic(), links.ConfidenceNone(), now)
	}

	// Append audit entry on the to-do for traceability. A coalesced fallback was already announced by the
	// PR-status channel, so it adds no second feed row (#34981); visible read-only items wake no supervisor.
	if (res.commitLedger || w != nil) && !res.coalesced && res.status != inboxlink.StatusVisible {
		conv := cmp.Or(supervisorOf(curTodo), curTodo.Origin)
		if _, err := s.appendFeedAt(ctx, conv, feedRouted, curTodo.ID, rec.Audit(snap.Sender, routedFromAssistant), now); err != nil {
			s.logf("task %s: todo forward audit feed: %v", curTodo.ID, err)
		}
	}
	// If the task is in reviewNeedsUser and auto-forward delivered to the bound Agent (not already to the supervisor),
	// also emit a non-destructive external-info wake so supervision can evaluate superseding the pending ask (#13112).
	if res.commitLedger && res.status != TodoForwardFallback {
		s.emitForwardNeedsUserInfo(ctx, curTodo, snap, m.canonicalURL, prs)
	}
}

// emitForwardNeedsUserInfo wakes the supervisor with the forwarded item when the task waits for the owner's decision.
// It shares the "inbox:" key shape and round suffix used by superviseInbox, so the two paths dedupe on one wake.
func (s *Service) emitForwardNeedsUserInfo(ctx context.Context, curTodo Todo, snap record.InboxItem, canonicalURL string, prs []string) {
	if !needsUserWakeEligible(curTodo) {
		return
	}
	if foreign, err := s.inboxForeignPRChecked(ctx, curTodo, snap.ID, prs); !foreign || err != nil { // unread: its recheck reads them
		s.emitNeedsUserInboxInfo(ctx, curTodo, prompts.SuperviseInbox{Item: snap.ID, Title: clip(oneLine(snap.Title), 80), Sender: clip(oneLine(snap.Sender), 40),
			Preview: clip(oneLine(snap.Preview), 140), Count: max(snap.Count, 1), URL: canonicalURL, PRs: prs}, "inbox:"+snap.ID+"@"+snap.Last)
	}
}

func (s *Service) inboxForwardWakeEntry(ctx context.Context, g superviseSignal, web string) (prompts.SuperviseEntry, bool, bool) {
	t, ok := s.todoNow(g.Todo)
	if !ok || !taskOpen(t) || t.Supervision == nil {
		return prompts.SuperviseEntry{}, false, false
	}
	if err := s.inboxReady(ctx); err != nil {
		return prompts.SuperviseEntry{}, false, true
	}
	it, there := s.inbox.ItemCopy(g.Inbox.Item)
	if prs := taskapp.PRKeys(s.inboxLinks().PRsNow(g.Inbox.Item, g.Inbox.URL, g.Inbox.PRs...)); !there || s.stalePRWake(ctx, &it) {
		return prompts.SuperviseEntry{}, false, false
	} else if foreign, err := s.inboxForeignPRChecked(ctx, t, g.Inbox.Item, prs); foreign || err != nil { // another task's PR: only one this task waits on now holds
		excluded, xerr := s.stagePRExclusions(ctx, t.ID)
		if wait, _ := todobook.InboxForwardWait(t); cmp.Or(err, xerr) != nil || !taskapp.WaitsOnPR(wait, it.Kind, prs, excluded) {
			return prompts.SuperviseEntry{}, false, cmp.Or(err, xerr) != nil
		}
	}
	if allowed, err := s.inboxItemModelAllowed(ctx, it.ID); !allowed || err != nil {
		return prompts.SuperviseEntry{}, false, err != nil
	}
	e := prompts.SuperviseEntry{ID: t.ID, Title: t.Title, Kind: sigInbox, Detail: g.Detail,
		Link: todoLink(web, t.ID), Quiet: t.Quiet, Inbox: g.Inbox}
	s.setEntryTaskContext(ctx, t, web, &e)
	return e, true, false
}

type resolvedBoundAgent struct {
	unreachable bool
	session     proto.Session
	found       bool
	reason      string
}

// resolveLatestBoundAgent resolves the matched open to-do's latest bound Agent (machine + session_id).
// Prefers the latest active live session; if all bound sessions are stopped/offline, returns the latest stopped one.
func (s *Service) resolveLatestBoundAgent(ctx context.Context, t Todo, eligible ...func(proto.Session) bool) resolvedBoundAgent {
	var active []taskapp.ForwardBinding
	for _, a := range t.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil && a.StartError == "" && a.MachineID != "" && a.SessionID != "" {
			active = append(active, taskapp.NewForwardBinding(a.MachineID, a.SessionID, a.LinkedAt))
		}
	}
	reachable := func(id string) bool { m, ok := s.device(ctx, id); return ok && m.Reachable }
	session, found, reason, unreachable := taskapp.LatestForwardSession(ctx, active, reachable, s.sessions, eligible...)
	return resolvedBoundAgent{session: session, found: found, reason: reason, unreachable: unreachable}
}

// deliverInboxForwardToTodo sends, queues, or resumes the bound Agent, falling back to the supervising conversation on definite unavailability.
// When a previous attempt returned an ambiguous (sendUnknown) outcome, pending carries its target and client_msg_id so
// retries go exclusively through the node's idempotent send/resume path without emitting a duplicate supervisor fallback.
func (s *Service) deliverInboxForwardToTodo(ctx context.Context, it *record.InboxItem, t Todo, canonicalURL, envelope string, pending *inboxTodoForwardRecord, wait bool, checks ...func() bool) todoForwardDelivery {
	// Dispatch cannot rely on a display snapshot, even within one request.
	ctx = devicelist.Live(withoutRequestDeviceMemo(ctx))
	check := func() bool { return len(checks) == 0 || checks[0]() }
	clientMsgID := namedClientID("inbox-todo-forward\n" + it.ID + "\n" + t.ID + "\n" + it.Last)
	if pending != nil && pending.ClientMsgID != "" {
		clientMsgID = pending.ClientMsgID.String()
	}

	if it.Source == inboxPostSource && it.Kind == inboxcontext.DeploymentSkipKind {
		if pending == nil && it.NowKey() != NowDoneMuted {
			if delivery, handled := s.forwardDeploymentSkipToWait(ctx, it, t, canonicalURL); handled {
				return delivery
			}
		}
		if s.stalePRWake(ctx, it) {
			return todoForwardDelivery{}
		}
	}

	if pending != nil && pending.Status == TodoForwardFallback {
		return s.fallbackInboxForwardToSupervisor(ctx, it, t, canonicalURL, envelope, pending.Reason, check, pending)
	}
	if pending != nil && pending.MachineID != "" && pending.SessionID != "" {
		return s.retryUncertainInboxForward(ctx, it, t, canonicalURL, envelope, *pending, clientMsgID, check)
	}

	// An event is evidence for the supervisor to verify, not authorization to restart a parked worker.
	if it.NowKey() == NowDoneMuted || t.Supervision != nil && t.Supervision.Parking() != nil {
		if !inboxlink.ForwardWakesSupervisor(it.Kind, canonicalURL, needsUserWakeEligible(t), wait, inboxlink.PRStatusUrgent(todobook.PrFacts(t, canonicalURL))) {
			return todoForwardDelivery{status: inboxlink.StatusVisible, commitLedger: true, reason: "read-only PR activity stays in the Inbox while parked"}
		}
		var delivery todoForwardDelivery
		if !s.prFeedback.announceDelivered(s.inboxPRObservation(t, canonicalURL), func() bool {
			delivery = s.fallbackInboxForwardToSupervisor(ctx, it, t, canonicalURL, envelope, todobook.ReviewParked, check, nil)
			return delivery.status == TodoForwardFallback
		}) {
			return todoForwardDelivery{status: TodoForwardFallback, reason: "coalesced with the PR-status route", commitLedger: true, coalesced: true}
		}
		return delivery
	}

	resolved := s.resolveLatestBoundAgent(ctx, t)
	if !resolved.found {
		return s.fallbackOrKeepVisible(ctx, it, t, canonicalURL, envelope, resolved.reason, wait, check, nil)
	}
	c := resolved.session
	if c.Status == proto.StatusOffline || c.ReadOnlyReason == "stopped" {
		return s.fallbackOrKeepVisible(ctx, it, t, canonicalURL, envelope, "the bound Agent is stopped", wait, check, nil)
	}

	working := c.Status == proto.StatusWorking || c.State == proto.StateWorking
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	text, err := s.budgetInboxForward(sctx, c.MachineID, c.SessionID, clientMsgID, it, canonicalURL, envelope)
	if err != nil {
		return todoForwardDelivery{status: TodoForwardFailed, reason: err.Error()}
	}
	params := inboxcontext.ForwardParams(c.SessionID, text, clientMsgID)
	intent := inboxTodoForwardRecord{
		InboxItemID: wireids.InboxItemID(it.ID), TodoID: wireids.TodoID(t.ID), Last: it.Last, CanonicalURL: canonicalURL,
		Status: todoForwardUncertain, MachineID: wireids.MachineID(c.MachineID), SessionID: wireids.SessionID(c.SessionID), ClientMsgID: wireids.ClientMsgID(clientMsgID), ForwardedAt: time.Now().UTC(),
	}
	if !s.beginForward(ctx, intent, func() bool { return check() && s.forwardTargetCurrent(ctx, t, c, check) }) {
		return todoForwardDelivery{}
	}
	if err := s.call(sctx, c.MachineID, DeviceSessionSend, params, nil); err != nil {
		if sendUnknown(err) {
			return todoForwardDelivery{status: todoForwardUncertain, machineID: c.MachineID, sessionID: c.SessionID, clientMsgID: clientMsgID, reason: clip(oneLine(err.Error()), 240), uncertain: true}
		}
		// A definite refusal is the only worker result that permits a new destination.
		if s.inbox.forwards.Intent(ctx, s.store(), intent, false) != nil {
			return todoForwardDelivery{}
		}
		return s.fallbackOrKeepVisible(ctx, it, t, canonicalURL, envelope, clip(oneLine(err.Error()), 240), wait, check, nil)
	}
	status := TodoForwardSent
	if working {
		status = TodoForwardQueued
	}
	return todoForwardDelivery{status: status, machineID: c.MachineID, sessionID: c.SessionID, clientMsgID: clientMsgID, commitLedger: true}
}

// Each supervisor conversation gets one verification notice per event
// version, even across task changes and manager restarts.
func (s *Service) noticeUnconfirmedForward(ctx context.Context, t Todo, it *record.InboxItem, pending inboxTodoForwardRecord, url string, check func() bool) {
	_, conv := s.resolveFallbackSupervisorConversation(ctx, t)
	if conv == "" {
		return
	}
	id := namedClientID("inbox verify\n" + it.ID + "\n" + pending.Last + "\n" + conv)
	_, _, sourceURL, _ := inboxlink.RefOf(it).Parts()
	text := i18n.T(s.lang(ctx), "assistant-conversations.inbox_verify_delivery", i18n.Args{"url": cmp.Or(sourceURL, url, pending.CanonicalURL)})
	if !check() {
		return
	}
	if _, err := s.appendFeedOnce(ctx, id, conv, feedNotice, t.ID, noticeBody{Text: text}); err != nil {
		s.logf("inbox: append verification notice: %v", err)
	}
}

// retryUncertainInboxForward resolves a previously ambiguous (sendUnknown) delivery exclusively through the original
// node's idempotent send/resume path using the same client_msg_id, never emitting an independent supervisor fallback.
func (s *Service) retryUncertainInboxForward(ctx context.Context, it *record.InboxItem, t Todo, canonicalURL, envelope string, pending inboxTodoForwardRecord, clientMsgID string, check func() bool) todoForwardDelivery {
	stayUncertain := func(reason string) todoForwardDelivery {
		return todoForwardDelivery{status: todoForwardUncertain, machineID: pending.MachineID.String(), sessionID: pending.SessionID.String(), clientMsgID: clientMsgID, wasResume: pending.WasResume, reason: clip(oneLine(reason), 240), uncertain: true}
	}

	wait := func(reason string, temporary bool) todoForwardDelivery {
		if !temporary || time.Since(pending.ForwardedAt) >= 3*time.Minute {
			s.noticeUnconfirmedForward(ctx, t, it, pending, canonicalURL, check)
		}
		return stayUncertain(reason)
	}
	if !slices.ContainsFunc(t.Agents, func(a TodoAgent) bool {
		return a.MachineID == pending.MachineID.String() && a.SessionID == pending.SessionID.String() && a.ReleasedAt == nil && a.DismissedAt == nil && a.StartError == ""
	}) {
		return wait("original binding removed", false)
	}
	if todobook.TodoParking(t) != nil || it.NowKey() == NowDoneMuted {
		return wait("waiting for the original task to resume", true)
	}
	am, ok := s.device(ctx, pending.MachineID.String())
	if !ok || !am.Reachable {
		return wait("waiting for the original device", true)
	}
	resolved := s.resolveLatestBoundAgent(ctx, t)
	if !resolved.found || resolved.session.MachineID != pending.MachineID.String() || resolved.session.SessionID != pending.SessionID.String() {
		return wait("waiting for the original Agent binding", resolved.unreachable)
	}
	matched := resolved.session
	envelope, err := s.budgetInboxForward(ctx, matched.MachineID, matched.SessionID, clientMsgID, it, canonicalURL, envelope)
	if err != nil {
		return stayUncertain(err.Error())
	}
	stopped := matched.Status == proto.StatusOffline || matched.ReadOnlyReason == "stopped"
	if stopped {
		if !pending.WasResume {
			return wait("original session stopped", true)
		}
		supervisorSelf := supervisorOf(t)
		if supervisorSelf == "" {
			supervisorSelf = t.Origin
		}
		resumeWhy := fmt.Sprintf("auto-forwarded Inbox event for %s", canonicalURL)
		if err := eventMayResume(matched); err != nil {
			return stayUncertain(err.Error())
		}
		if err := s.resumeAllowed(ctx, supervisorSelf, am, matched, resumeWhy, nil, resumeReview{}); err != nil {
			return stayUncertain(err.Error())
		}
		params := inboxcontext.ForwardParams(matched.SessionID, envelope, clientMsgID)
		if !check() || !s.forwardTargetCurrent(ctx, t, matched, check) {
			return stayUncertain("task changed before resume")
		}
		if _, err := s.resumeAndSend(ctx, supervisorSelf, am, matched, params, resumeWhy, envelope, "", nil); err != nil {
			return stayUncertain(err.Error())
		}
		return todoForwardDelivery{status: TodoForwardResumed, machineID: matched.MachineID, sessionID: matched.SessionID, clientMsgID: clientMsgID, commitLedger: true}
	}

	working := matched.Status == proto.StatusWorking || matched.State == proto.StateWorking
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	params := inboxcontext.ForwardParams(matched.SessionID, envelope, clientMsgID)
	if !check() || !s.forwardTargetCurrent(ctx, t, matched, check) {
		return stayUncertain("task changed before retry")
	}
	if err := s.call(sctx, matched.MachineID, DeviceSessionSend, params, nil); err != nil {
		return stayUncertain(err.Error())
	}
	status := TodoForwardSent
	if working {
		status = TodoForwardQueued
	}
	return todoForwardDelivery{status: status, machineID: matched.MachineID, sessionID: matched.SessionID, clientMsgID: clientMsgID, commitLedger: true}
}

// resolveFallbackSupervisorConversation picks the supervising conversation for a mandatory inbox auto-forward fallback.
// It is controlled strictly by inbox.todo_forward.enabled (never gated by assistant.inbox_signals), remains valid for
// owner-waiting tasks, and routes leader-agent-supervised tasks to the supervising conversation above the leader.
func (s *Service) resolveFallbackSupervisorConversation(ctx context.Context, t Todo) (machineID, convID string) {
	here := s.settings(ctx)
	if here.MachineID == "" {
		return "", ""
	}
	if t.Supervision == nil && t.Origin == "" {
		return "", ""
	}

	var candidates []string
	add := func(id string) {
		if id == "" || slices.Contains(candidates, id) {
			return
		}
		if _, _, isLeaderAgent := parseLeaderRef(id); isLeaderAgent {
			return
		}
		candidates = append(candidates, id)
	}

	if t.Supervision != nil {
		sup := t.Supervision.Supervisor
		if _, _, isLeaderAgent := parseLeaderRef(sup); isLeaderAgent {
			if up, _ := s.supervisorAboveTask(ctx, t); up != "" {
				add(up)
			}
			add(here.Main)
		} else {
			if sup != "" {
				add(sup)
			}
			if sup == "" || sup == here.Main {
				add(s.ownSupervisor(here))
			}
		}
		add(t.Origin)
		add(here.Main)
	} else {
		add(t.Origin)
	}

	// Prefer a currently listed assistant conversation on its authoritative computer.
	for _, id := range candidates {
		m := s.directionMachine(ctx, here, id)
		if c, ok := s.session(ctx, m, id); ok && c.Assistant {
			return cmp.Or(c.MachineID, m), id
		}
	}
	// Otherwise fall back to the first valid supervising conversation (durable queue delivers once it reconnects).
	for _, id := range candidates {
		if id == here.Main || (id != "" && id == here.BackgroundSupervisor) {
			return s.directionMachine(ctx, here, id), id
		}
	}
	if len(candidates) > 0 {
		return s.directionMachine(ctx, here, candidates[0]), candidates[0]
	}
	return "", ""
}

func (s *Service) deliverFallbackRelay(ctx context.Context, machineID, convID string, msg relayMsg, check func() bool) (accepted bool, failReason string, ambiguous bool) {
	c, ok := s.session(ctx, machineID, convID)
	queue := !ok || c.Starting || s.relayReplacing(convID) || c.Status == proto.StatusWorking || s.relayWaits(convID, msg)
	if !check() {
		return false, "", false
	}
	if queue {
		n, err := s.queueRelayDurable(convID, msg)
		if err != nil || n == 0 {
			return false, "supervisor queue unavailable", false
		}
		s.publish(ctx)
		if ok {
			if c.Status != proto.StatusWorking && !c.Starting {
				s.drainRelays(machineID, []proto.Session{c})
			} else {
				s.drainIfIdle(ctx, machineID, convID)
			}
		}
		return true, "", false
	}
	if err := s.tryDirectRelay(ctx, machineID, convID, &msg); err != nil {
		if s.refusedDirect(ctx, machineID, convID, msg, err) {
			return false, "supervisor delivery refused", false
		}
		if !check() {
			return false, "", sendUnknown(err)
		}
		s.logf("inbox: todo forward fallback to %s: %v; queueing", short(convID), err)
		n, qerr := s.queueRelayDurable(convID, msg)
		if qerr != nil || n == 0 {
			return false, "supervisor delivery failed", sendUnknown(err)
		}
		s.publish(ctx)
		s.scheduleQueuedRetry(machineID, convID, err)
		return true, "", false
	}
	return true, "", false
}

func (s *Service) fallbackInboxForwardToSupervisor(ctx context.Context, it *record.InboxItem, t Todo, canonicalURL, envelope, reason string, check func() bool, pending *inboxTodoForwardRecord) todoForwardDelivery {
	reason = clip(oneLine(reason), 240)
	machineID, convID := s.resolveFallbackSupervisorConversation(ctx, t)
	if pending != nil && (pending.SessionID.String() != convID || pending.MachineID.String() != machineID) {
		s.noticeUnconfirmedForward(ctx, t, it, *pending, canonicalURL, check)
		return todoForwardDelivery{}
	}
	if machineID == "" || convID == "" {
		return todoForwardDelivery{status: TodoForwardFailed, reason: reason + " (no supervising conversation)", commitLedger: false}
	}
	key := namedClientID("inbox-todo-forward-fallback\n" + it.ID + "\n" + t.ID + "\n" + it.Last)
	if pending != nil && pending.ClientMsgID != "" {
		key = pending.ClientMsgID.String()
	}
	envelope, err := s.budgetInboxForward(ctx, machineID, convID, key, it, canonicalURL, envelope)
	if err != nil {
		if pending != nil {
			return todoForwardDelivery{uncertain: true}
		}
		return todoForwardDelivery{status: TodoForwardFailed, reason: err.Error()}
	}
	intent := inboxTodoForwardRecord{
		InboxItemID: wireids.InboxItemID(it.ID), TodoID: wireids.TodoID(t.ID), Last: it.Last, CanonicalURL: canonicalURL,
		Status: TodoForwardFallback, MachineID: wireids.MachineID(machineID), SessionID: wireids.SessionID(convID), ClientMsgID: wireids.ClientMsgID(key), Reason: reason, ForwardedAt: time.Now().UTC(),
	}
	if pending == nil && !s.beginForward(ctx, intent, check) {
		return todoForwardDelivery{}
	}
	accepted, failReason, ambiguous := s.relayFallbackNotice(ctx, t, machineID, convID, key, canonicalURL, reason, envelope, check)
	if !accepted {
		// A refusal on a retry cannot rule out earlier acceptance.
		if pending != nil || ambiguous {
			return todoForwardDelivery{uncertain: true}
		}
		if err := s.inbox.forwards.Intent(ctx, s.store(), intent, false); err != nil {
			s.logf("inbox: withdraw rejected relay: %v", err)
		}
		if failReason == "" {
			return todoForwardDelivery{}
		}
		return todoForwardDelivery{status: TodoForwardFailed, reason: reason + " (" + failReason + ")"}
	}
	return todoForwardDelivery{status: TodoForwardFallback, machineID: machineID, sessionID: convID, reason: reason, commitLedger: true}
}

func (s *Service) relayFallbackNotice(ctx context.Context, t Todo, machineID, convID, onceID, url, reason, body string, check func() bool) (accepted bool, failReason string, ambiguous bool) {
	return s.deliverFallbackRelay(ctx, machineID, convID, relayMsg{
		From: t.ID, FromTitle: i18n.T(s.lang(ctx), "assistant-conversations.task_notice_source", i18n.Args{"title": clip(oneLine(t.Title), 60)}),
		Tool: noticeTool, Text: inboxcontext.ForwardFallbackNotice(t.Title, t.ID, url, reason, body), OnceID: onceID, At: time.Now().UTC(),
	}, check)
}

// forwardInboxFailure runs synchronously under the durable observation claim.
// A single Inbox receipt selects the task. The PR outbox continues to own the
// transport, including receipts from before Inbox forwarding was enabled.
func (s *Service) forwardInboxFailure(ctx context.Context, t Todo, held *TaskReview, p stages.TodoPRStatus, previous *stages.TodoPRStatus, forward bool) error {
	identity, link, err := repository.ParseTaskLink(p.URL)
	if err != nil || link.Kind != "pull_request" {
		return err
	}
	key := stages.CILedgerKey(p.URL, p.HeadOID, namedClientID)
	s.prEventLocks.acquire(key)
	defer s.prEventLocks.release(key)
	box, ok := s.todoOutbox()
	if !ok {
		return errors.New("missing CI receipt store")
	}
	parked := parkedPREvent(held, p)
	waiting := held != nil && held.AgentWait != nil && held.AgentWait.Outcome == ""
	eligible := !waiting && !needsUserWakeEligible(t) && t.CIGoesToAgent(p.URL, forward, parked, s.prEventsRouteToAgentOn(ctx))
	file := func(n todoruntime.Notice) (bool, error) {
		p, err := p.Announced(n)
		if err != nil {
			return false, err
		}
		thing := inboxcontext.FailureNotice(s.lang(ctx), link.CanonicalURL, identity.Path, p.FailingCheck.Branch, cmp.Or(p.Title, p.URL), p.HeadOID, p.FailingCheck.Name, n.Row(), n.At())
		it := &record.InboxItem{ID: source.ItemID(identity.Provider, thing.Thread, thing.Last), Source: identity.Provider, Account: identity.Provider, StartedAt: thing.At, Count: 1, SourceTrusted: new(bool)}
		source.FillConnector(it, thing)
		return s.inbox.RecordActivity(ctx, it, eligible || waiting)
	}
	owner := ""
	if eligible {
		owner = t.ID
	}
	failure, err := p.CIFailure(key, previous, namedClientID)
	if err != nil {
		return err
	}
	confirm := func() (bool, error) {
		latest, err := s.readInboxCI(ctx, todobook.CiPRURL.FindStringSubmatch(link.CanonicalURL)) // only a pass read there asks
		return latest.HeadOID == p.HeadOID && latest.State == "open" && latest.Checks == "failure", err
	}
	return box.RouteActivity(ctx, failure.By(t.ID), owner, forward, confirm, p.EarlierCI(ctx, box, taskapp.NormalizePRURL(p.URL), link.CanonicalURL, namedClientID), file, func(n todoruntime.Notice) error {
		if err := s.settleInboxFailure(ctx, p, ""); err != nil {
			return err
		}
		p, err := p.Announced(n)
		if err != nil {
			return err
		}
		ev := prFailureEvent(p, t.ID, parked, held)
		ev.Inbox, ev.ActivityKey = forward, key
		if !eligible { // begun before it waited or asked: told if the outbox has it
			return box.Sent(ctx, prEventDeliveryKey(ev), nil)
		}
		answer, err := s.routePREvent(ctx, t, ev, nil)
		if err == nil && answer.cause != nil {
			err = s.queuePRFallback(ctx, t, ev, answer)
		}
		return box.Sent(ctx, prEventDeliveryKey(ev), err)
	})
}

func (s *Service) settleInboxFailure(ctx context.Context, p stages.TodoPRStatus, current string) error {
	return s.inbox.SettleActivity(ctx, "ci_failed", taskapp.NormalizePRURL(p.URL), "pr-ci:", current, p.CheckedAt)
}

// leaveInboxFailure ends what an observation shows is over: every item once the checks passed or the PR closed, those of
// earlier commits after a push. A pass is kept for every task on the PR. Checks that only run again end nothing.
func (s *Service) leaveInboxFailure(ctx context.Context, t Todo, p stages.TodoPRStatus) error {
	if p.State == "open" && p.Checks != "success" {
		return s.settleInboxFailure(ctx, p, p.HeadOID)
	}
	if box, ok := s.todoOutbox(); ok && p.State == "open" {
		others, err := s.todos.read(ctx, nil, func(o *Todo) bool {
			return o.ID != t.ID && taskOpen(*o) && taskapp.PRAmong(append([]string{o.PRURL}, o.PRs...), p.URL) != ""
		})
		if err != nil {
			return err
		}
		if err := box.PassActivity(ctx, stages.CILedgerKey(p.URL, p.HeadOID, namedClientID), p.CheckedAt, len(others) > 0, false); err != nil {
			return err
		}
	}
	return s.settleInboxFailure(ctx, p, "")
}

// A GitHub branch notification has no reliable check identity. For a linked
// delivery PR, read the same forge facts as the poller and share its claim.
// A failed read leaves the notification open for the next forwarding pass.
func (s *Service) observeInboxCI(ctx context.Context, snap record.InboxItem, m todoForwardMatch) bool {
	prs, _ := inboxlink.PRs(&snap)
	identity, _, err := repository.ParseTaskLink(m.canonicalURL)
	if err != nil || identity.Provider != snap.Source || len(prs) != 1 || taskapp.NormalizePRURL(prs[0]) != taskapp.NormalizePRURL(m.canonicalURL) {
		return false
	}
	match := todobook.CiPRURL.FindStringSubmatch(m.canonicalURL)
	if match == nil {
		return false
	}
	delivers, err := s.stageDelivery(ctx, m.todo.ID, m.canonicalURL)
	if err != nil || !delivers {
		return err != nil
	}
	at := time.Now().UTC()
	p, err := s.readInboxCI(ctx, match)
	if err != nil {
		s.logf("inbox: refresh CI for %s: %v", m.canonicalURL, err)
		return true
	}
	if p.Checks == "failure" && (!p.Own || p.HeadOID == "") {
		return false
	}
	p.URL, p.CheckedAt = taskapp.PRAmong(append([]string{m.todo.PRURL}, m.todo.PRs...), m.canonicalURL), at // as the task spells it
	if err := s.applyPRStatus(ctx, m.todo, p); err != nil {
		s.logf("inbox: observe CI for %s: %v", p.URL, err)
	} else if p.Checks == "success" || p.State == "closed" || p.State == "merged" || p.Checks == "failure" && p.Own {
		if err := s.inbox.SettleMirror(ctx, snap.ID, snap.Last, at); err != nil {
			s.logf("inbox: settle CI notification %s: %v", snap.ID, err)
		}
	}
	return true
}

// Match the *current* failure to the exact archived activity. When in doubt,
// collect the notification normally and let forwarding retry the forge read.
func (s *Service) matchesCIActivity(ctx context.Context, url, last string) bool {
	box, ok := s.todoOutbox()
	p, err := s.readInboxCI(ctx, todobook.CiPRURL.FindStringSubmatch(url))
	if !ok || err != nil || !p.Own || p.State != "open" || p.Checks != "failure" {
		return false
	}
	owner, row := box.HandedActivity(ctx, stages.CILedgerKey(url, p.HeadOID, namedClientID), todoruntime.ActivityChecks(p.CIEventID(time.Time{})))
	if owner == "" || last != "pr-ci:"+row {
		return false
	}
	t, ok := s.todoNow(owner)
	facts := todobook.PrFacts(t, url)
	return ok && taskOpen(t) && facts != nil && facts.Checks == "failure" && facts.HeadOID == p.HeadOID
}
