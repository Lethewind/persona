package platformtest

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// A test that needs the store to fail, wait or count one call replaces one or two of the database's methods. A fake
// that embeds *db.DB for that gets a compiler-written wrapper for each of the database's ~950 methods, twice (for the
// type and its pointer), and its test package compiles every one: about 0.16 s and 50 MB of the assistant root
// package's test compile per fake (#24085). So a fake holds the database in a field and declares only the methods it
// replaces, and OverrideDB (OverrideRepos for a *repositorystore.Store) makes it a store. DBOverride embeds the database
// once, here, and sends each method it declares below to the fake when the fake has that method. Its method set is the
// database's, as the fake's was, so the code's type assertions on the store see what they saw. A fake method it would
// not send panics in OverrideDB, naming the method to add below.

// DBOverride is a database whose methods declared below go to the fake when the fake has them.
type DBOverride struct {
	*db.DB
	over any
}

// OverrideDB is base with the methods of over, a test's fake, in place of base's.
func OverrideDB(base *db.DB, over any) DBOverride {
	o := DBOverride{DB: base, over: over}
	mustForward(o, over)
	return o
}

// RepoOverride is DBOverride for a fake of the repository store.
type RepoOverride struct {
	*repositorystore.Store
	over any
}

// OverrideRepos is base with the methods of over, a test's fake, in place of base's.
func OverrideRepos(base *repositorystore.Store, over any) RepoOverride {
	o := RepoOverride{Store: base, over: over}
	mustForward(o, over)
	return o
}

func (o DBOverride) TurnExecutionExists(ctx context.Context, machine, session, clientMsgID string) (bool, error) {
	if f, ok := o.over.(interface {
		TurnExecutionExists(context.Context, string, string, string) (bool, error)
	}); ok {
		return f.TurnExecutionExists(ctx, machine, session, clientMsgID)
	}
	return o.DB.TurnExecutionExists(ctx, machine, session, clientMsgID)
}

func (o DBOverride) AddWorkEvent(ctx context.Context, e db.WorkEvent) error {
	if f, ok := o.over.(interface {
		AddWorkEvent(context.Context, db.WorkEvent) error
	}); ok {
		return f.AddWorkEvent(ctx, e)
	}
	return o.DB.AddWorkEvent(ctx, e)
}

func (o DBOverride) AppendFeed(ctx context.Context, row db.FeedRow) error {
	if f, ok := o.over.(interface {
		AppendFeed(context.Context, db.FeedRow) error
	}); ok {
		return f.AppendFeed(ctx, row)
	}
	return o.DB.AppendFeed(ctx, row)
}

func (o DBOverride) AssistantConversationTopics(ctx context.Context, key db.AssistantConversationTopicKey) (*db.AssistantConversationTopicSnapshot, error) {
	if f, ok := o.over.(interface {
		AssistantConversationTopics(context.Context, db.AssistantConversationTopicKey) (*db.AssistantConversationTopicSnapshot, error)
	}); ok {
		return f.AssistantConversationTopics(ctx, key)
	}
	return o.DB.AssistantConversationTopics(ctx, key)
}

func (o DBOverride) AutoDoneTodo(ctx context.Context, id string, reason string, at time.Time, workSince time.Time, guard func() error, runs ...*db.TodoRun) (*db.TodoRow, bool, error) {
	if f, ok := o.over.(interface {
		AutoDoneTodo(context.Context, string, string, time.Time, time.Time, func() error, ...*db.TodoRun) (*db.TodoRow, bool, error)
	}); ok {
		return f.AutoDoneTodo(ctx, id, reason, at, workSince, guard, runs...)
	}
	return o.DB.AutoDoneTodo(ctx, id, reason, at, workSince, guard, runs...)
}

func (o DBOverride) AutoLinkUnlinkedTodoAgent(ctx context.Context, todoID string, machineID string, sessionID string, title string, cwd string, agent string, startError string, source string, via string, linkedAt time.Time, run *db.TodoRun) (bool, []string, error) {
	if f, ok := o.over.(interface {
		AutoLinkUnlinkedTodoAgent(context.Context, string, string, string, string, string, string, string, string, string, time.Time, *db.TodoRun) (bool, []string, error)
	}); ok {
		return f.AutoLinkUnlinkedTodoAgent(ctx, todoID, machineID, sessionID, title, cwd, agent, startError, source, via, linkedAt, run)
	}
	return o.DB.AutoLinkUnlinkedTodoAgent(ctx, todoID, machineID, sessionID, title, cwd, agent, startError, source, via, linkedAt, run)
}

func (o DBOverride) CompareSettingRevision(ctx context.Context, key string, expectedRev int64, value any) (int64, bool, error) {
	if f, ok := o.over.(interface {
		CompareSettingRevision(context.Context, string, int64, any) (int64, bool, error)
	}); ok {
		return f.CompareSettingRevision(ctx, key, expectedRev, value)
	}
	return o.DB.CompareSettingRevision(ctx, key, expectedRev, value)
}

func (o DBOverride) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	if f, ok := o.over.(interface {
		CompareSettingsRevisions(context.Context, map[string]int64, map[string]any) (map[string]int64, bool, error)
	}); ok {
		return f.CompareSettingsRevisions(ctx, expected, values)
	}
	return o.DB.CompareSettingsRevisions(ctx, expected, values)
}

func (o DBOverride) ConversationDeletion(ctx context.Context, machine string, session string) (json.RawMessage, bool, error) {
	if f, ok := o.over.(interface {
		ConversationDeletion(context.Context, string, string) (json.RawMessage, bool, error)
	}); ok {
		return f.ConversationDeletion(ctx, machine, session)
	}
	return o.DB.ConversationDeletion(ctx, machine, session)
}

func (o DBOverride) ConversationHistory(ctx context.Context, machine string, session string) (*db.ConversationHistory, error) {
	if f, ok := o.over.(interface {
		ConversationHistory(context.Context, string, string) (*db.ConversationHistory, error)
	}); ok {
		return f.ConversationHistory(ctx, machine, session)
	}
	return o.DB.ConversationHistory(ctx, machine, session)
}

func (o DBOverride) ConversationItems(ctx context.Context, machine string, session string, history string, after int, through int, limit int, newest bool) ([]logwire.Item, error) {
	if f, ok := o.over.(interface {
		ConversationItems(context.Context, string, string, string, int, int, int, bool) ([]logwire.Item, error)
	}); ok {
		return f.ConversationItems(ctx, machine, session, history, after, through, limit, newest)
	}
	return o.DB.ConversationItems(ctx, machine, session, history, after, through, limit, newest)
}

func (o DBOverride) ConversationNavigationIndex(ctx context.Context, machine string, session string, history string, through int, metaOnly bool, highlights bool, pendingToolUseIDs []string, starredItemIDs []string) (db.NavigationIndexResult, error) {
	if f, ok := o.over.(interface {
		ConversationNavigationIndex(context.Context, string, string, string, int, bool, bool, []string, []string) (db.NavigationIndexResult, error)
	}); ok {
		return f.ConversationNavigationIndex(ctx, machine, session, history, through, metaOnly, highlights, pendingToolUseIDs, starredItemIDs)
	}
	return o.DB.ConversationNavigationIndex(ctx, machine, session, history, through, metaOnly, highlights, pendingToolUseIDs, starredItemIDs)
}

func (o DBOverride) CreateTodo(ctx context.Context, t db.TodoRow) error {
	if f, ok := o.over.(interface {
		CreateTodo(context.Context, db.TodoRow) error
	}); ok {
		return f.CreateTodo(ctx, t)
	}
	return o.DB.CreateTodo(ctx, t)
}

func (o DBOverride) DeleteTodo(ctx context.Context, id string) error {
	if f, ok := o.over.(interface {
		DeleteTodo(context.Context, string) error
	}); ok {
		return f.DeleteTodo(ctx, id)
	}
	return o.DB.DeleteTodo(ctx, id)
}

func (o DBOverride) EditTodo(ctx context.Context, id string, e db.TodoEdit, updatedAt time.Time) (*db.TodoRow, error) {
	if f, ok := o.over.(interface {
		EditTodo(context.Context, string, db.TodoEdit, time.Time) (*db.TodoRow, error)
	}); ok {
		return f.EditTodo(ctx, id, e, updatedAt)
	}
	return o.DB.EditTodo(ctx, id, e, updatedAt)
}

func (o DBOverride) FeedConversations(ctx context.Context, refs []string, kinds []string) (map[string][]string, error) {
	if f, ok := o.over.(interface {
		FeedConversations(context.Context, []string, []string) (map[string][]string, error)
	}); ok {
		return f.FeedConversations(ctx, refs, kinds)
	}
	return o.DB.FeedConversations(ctx, refs, kinds)
}

func (o DBOverride) FeedItem(ctx context.Context, id string) (*db.FeedRow, error) {
	if f, ok := o.over.(interface {
		FeedItem(context.Context, string) (*db.FeedRow, error)
	}); ok {
		return f.FeedItem(ctx, id)
	}
	return o.DB.FeedItem(ctx, id)
}

func (o DBOverride) FinishStandingInteraction(ctx context.Context, setting string, grant string, ix proto.Interaction, resolution proto.Resolution, decision db.TodoDecisionRow, taskUpdatedAt time.Time) error {
	if f, ok := o.over.(interface {
		FinishStandingInteraction(context.Context, string, string, proto.Interaction, proto.Resolution, db.TodoDecisionRow, time.Time) error
	}); ok {
		return f.FinishStandingInteraction(ctx, setting, grant, ix, resolution, decision, taskUpdatedAt)
	}
	return o.DB.FinishStandingInteraction(ctx, setting, grant, ix, resolution, decision, taskUpdatedAt)
}

func (o DBOverride) CommitTodoDecisionAnswer(ctx context.Context, r db.TodoDecisionRow, a any) (db.TodoDecisionRow, bool, error) {
	if f, ok := o.over.(interface {
		CommitTodoDecisionAnswer(context.Context, db.TodoDecisionRow, any) (db.TodoDecisionRow, bool, error)
	}); ok {
		return f.CommitTodoDecisionAnswer(ctx, r, a)
	}
	return o.DB.CommitTodoDecisionAnswer(ctx, r, a)
}

func (o DBOverride) InsertTodoDecision(ctx context.Context, r db.TodoDecisionRow) (bool, error) {
	if f, ok := o.over.(interface {
		InsertTodoDecision(context.Context, db.TodoDecisionRow) (bool, error)
	}); ok {
		return f.InsertTodoDecision(ctx, r)
	}
	return o.DB.InsertTodoDecision(ctx, r)
}

func (o DBOverride) InteractionOutcome(ctx context.Context, id string) (string, *proto.Resolution, error) {
	if f, ok := o.over.(interface {
		InteractionOutcome(context.Context, string) (string, *proto.Resolution, error)
	}); ok {
		return f.InteractionOutcome(ctx, id)
	}
	return o.DB.InteractionOutcome(ctx, id)
}

func (o DBOverride) InteractionRecord(ctx context.Context, id string) (*db.InteractionRecord, error) {
	if f, ok := o.over.(interface {
		InteractionRecord(context.Context, string) (*db.InteractionRecord, error)
	}); ok {
		return f.InteractionRecord(ctx, id)
	}
	return o.DB.InteractionRecord(ctx, id)
}

func (o DBOverride) LinkTaskBriefTodo(ctx context.Context, l db.TaskBriefTodoRow) (bool, error) {
	if f, ok := o.over.(interface {
		LinkTaskBriefTodo(context.Context, db.TaskBriefTodoRow) (bool, error)
	}); ok {
		return f.LinkTaskBriefTodo(ctx, l)
	}
	return o.DB.LinkTaskBriefTodo(ctx, l)
}

func (o DBOverride) LinkTodoAgentWithSource(ctx context.Context, todoID string, machineID string, sessionID string, title string, cwd string, agent string, startError string, source string, via string, linkedAt time.Time, runs ...*db.TodoRun) ([]string, error) {
	if f, ok := o.over.(interface {
		LinkTodoAgentWithSource(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error)
	}); ok {
		return f.LinkTodoAgentWithSource(ctx, todoID, machineID, sessionID, title, cwd, agent, startError, source, via, linkedAt, runs...)
	}
	return o.DB.LinkTodoAgentWithSource(ctx, todoID, machineID, sessionID, title, cwd, agent, startError, source, via, linkedAt, runs...)
}

func (o DBOverride) ListAllTodoAgents(ctx context.Context) ([]db.TodoAgentRow, error) {
	if f, ok := o.over.(interface {
		ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error)
	}); ok {
		return f.ListAllTodoAgents(ctx)
	}
	return o.DB.ListAllTodoAgents(ctx)
}

func (o DBOverride) ListAllTodoSpaces(ctx context.Context) ([]db.TodoSpaceRow, error) {
	if f, ok := o.over.(interface {
		ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error)
	}); ok {
		return f.ListAllTodoSpaces(ctx)
	}
	return o.DB.ListAllTodoSpaces(ctx)
}

func (o DBOverride) ListTodoBlockersByTodo(ctx context.Context, todoID string) ([]db.TodoBlockerRow, error) {
	if f, ok := o.over.(interface {
		ListTodoBlockersByTodo(context.Context, string) ([]db.TodoBlockerRow, error)
	}); ok {
		return f.ListTodoBlockersByTodo(ctx, todoID)
	}
	return o.DB.ListTodoBlockersByTodo(ctx, todoID)
}

func (o DBOverride) ListTodoDecisions(ctx context.Context, todoID string, all bool) ([]db.TodoDecisionRow, error) {
	if f, ok := o.over.(interface {
		ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error)
	}); ok {
		return f.ListTodoDecisions(ctx, todoID, all)
	}
	return o.DB.ListTodoDecisions(ctx, todoID, all)
}

func (o DBOverride) ListTodoReadinessBlockers(ctx context.Context, todoIDs []string) ([]db.TodoBlockerRow, error) {
	if f, ok := o.over.(interface {
		ListTodoReadinessBlockers(context.Context, []string) ([]db.TodoBlockerRow, error)
	}); ok {
		return f.ListTodoReadinessBlockers(ctx, todoIDs)
	}
	return o.DB.ListTodoReadinessBlockers(ctx, todoIDs)
}

func (o DBOverride) ListTodos(ctx context.Context) ([]db.TodoRow, error) {
	if f, ok := o.over.(interface {
		ListTodos(context.Context) ([]db.TodoRow, error)
	}); ok {
		return f.ListTodos(ctx)
	}
	return o.DB.ListTodos(ctx)
}

func (o DBOverride) NoteConversationInputBlocked(ctx context.Context, machine string, session string, epoch int64, input db.ConversationInput, reason string) error {
	if f, ok := o.over.(interface {
		NoteConversationInputBlocked(context.Context, string, string, int64, db.ConversationInput, string) error
	}); ok {
		return f.NoteConversationInputBlocked(ctx, machine, session, epoch, input, reason)
	}
	return o.DB.NoteConversationInputBlocked(ctx, machine, session, epoch, input, reason)
}

func (o DBOverride) PutConversationInboxItems(ctx context.Context, machine string, session string, rows []db.InboxRow) error {
	if f, ok := o.over.(interface {
		PutConversationInboxItems(context.Context, string, string, []db.InboxRow) error
	}); ok {
		return f.PutConversationInboxItems(ctx, machine, session, rows)
	}
	return o.DB.PutConversationInboxItems(ctx, machine, session, rows)
}

func (o DBOverride) PutInboxItem(ctx context.Context, id string, data []byte, updatedAt time.Time, doneAt *time.Time) error {
	if f, ok := o.over.(interface {
		PutInboxItem(context.Context, string, []byte, time.Time, *time.Time) error
	}); ok {
		return f.PutInboxItem(ctx, id, data, updatedAt, doneAt)
	}
	return o.DB.PutInboxItem(ctx, id, data, updatedAt, doneAt)
}

func (o DBOverride) PutSetting(ctx context.Context, key string, v any) error {
	if f, ok := o.over.(interface {
		PutSetting(context.Context, string, any) error
	}); ok {
		return f.PutSetting(ctx, key, v)
	}
	return o.DB.PutSetting(ctx, key, v)
}

func (o DBOverride) PutTaskBriefState(ctx context.Context, id string, state json.RawMessage, at time.Time) (bool, error) {
	if f, ok := o.over.(interface {
		PutTaskBriefState(context.Context, string, json.RawMessage, time.Time) (bool, error)
	}); ok {
		return f.PutTaskBriefState(ctx, id, state, at)
	}
	return o.DB.PutTaskBriefState(ctx, id, state, at)
}

func (o DBOverride) PutTodoSupervision(ctx context.Context, r db.TodoSupervisionRow) error {
	if f, ok := o.over.(interface {
		PutTodoSupervision(context.Context, db.TodoSupervisionRow) error
	}); ok {
		return f.PutTodoSupervision(ctx, r)
	}
	return o.DB.PutTodoSupervision(ctx, r)
}

func (o DBOverride) ReadTodoRun(ctx context.Context, id string) (db.TodoRun, error) {
	if f, ok := o.over.(interface {
		ReadTodoRun(context.Context, string) (db.TodoRun, error)
	}); ok {
		return f.ReadTodoRun(ctx, id)
	}
	return o.DB.ReadTodoRun(ctx, id)
}

func (o DBOverride) ResolveClaimedConversationDelivery(ctx context.Context, machine string, session string, epoch int64, input db.ConversationInput, operation string, outcome string) error {
	if f, ok := o.over.(interface {
		ResolveClaimedConversationDelivery(context.Context, string, string, int64, db.ConversationInput, string, string) error
	}); ok {
		return f.ResolveClaimedConversationDelivery(ctx, machine, session, epoch, input, operation, outcome)
	}
	return o.DB.ResolveClaimedConversationDelivery(ctx, machine, session, epoch, input, operation, outcome)
}

func (o DBOverride) ResolveHistoricalConversationDelivery(ctx context.Context, machine string, session string, epoch int64, input db.ConversationInput, outcome string) error {
	if f, ok := o.over.(interface {
		ResolveHistoricalConversationDelivery(context.Context, string, string, int64, db.ConversationInput, string) error
	}); ok {
		return f.ResolveHistoricalConversationDelivery(ctx, machine, session, epoch, input, outcome)
	}
	return o.DB.ResolveHistoricalConversationDelivery(ctx, machine, session, epoch, input, outcome)
}

func (o DBOverride) ReviewTodo(ctx context.Context, id string, reason string, accepted bool, at time.Time, ledger *db.TodoSupervisionRow, notice *db.FeedRow, expected db.TodoReviewGuard, guard func() error) (*db.TodoRow, bool, error) {
	if f, ok := o.over.(interface {
		ReviewTodo(context.Context, string, string, bool, time.Time, *db.TodoSupervisionRow, *db.FeedRow, db.TodoReviewGuard, func() error) (*db.TodoRow, bool, error)
	}); ok {
		return f.ReviewTodo(ctx, id, reason, accepted, at, ledger, notice, expected, guard)
	}
	return o.DB.ReviewTodo(ctx, id, reason, accepted, at, ledger, notice, expected, guard)
}

func (o DBOverride) SaveTodoThreadFollowups(ctx context.Context, id string, before json.RawMessage, next json.RawMessage) (json.RawMessage, bool, error) {
	if f, ok := o.over.(interface {
		SaveTodoThreadFollowups(context.Context, string, json.RawMessage, json.RawMessage) (json.RawMessage, bool, error)
	}); ok {
		return f.SaveTodoThreadFollowups(ctx, id, before, next)
	}
	return o.DB.SaveTodoThreadFollowups(ctx, id, before, next)
}

func (o DBOverride) Setting(ctx context.Context, key string, out any) (bool, error) {
	if f, ok := o.over.(interface {
		Setting(context.Context, string, any) (bool, error)
	}); ok {
		return f.Setting(ctx, key, out)
	}
	return o.DB.Setting(ctx, key, out)
}

func (o DBOverride) TaskPlan(ctx context.Context, id string) (*db.TaskPlanRow, error) {
	if f, ok := o.over.(interface {
		TaskPlan(context.Context, string) (*db.TaskPlanRow, error)
	}); ok {
		return f.TaskPlan(ctx, id)
	}
	return o.DB.TaskPlan(ctx, id)
}

func (o DBOverride) TaskPlansByID(ctx context.Context, ids []string) ([]db.TaskPlanRow, error) {
	if f, ok := o.over.(interface {
		TaskPlansByID(context.Context, []string) ([]db.TaskPlanRow, error)
	}); ok {
		return f.TaskPlansByID(ctx, ids)
	}
	return o.DB.TaskPlansByID(ctx, ids)
}

func (o DBOverride) TodoThreadState(ctx context.Context, id string) (json.RawMessage, error) {
	if f, ok := o.over.(interface {
		TodoThreadState(context.Context, string) (json.RawMessage, error)
	}); ok {
		return f.TodoThreadState(ctx, id)
	}
	return o.DB.TodoThreadState(ctx, id)
}

// Transaction hands the fake the code's fn as it is. The code reaches it on the store it type-asserts to a
// transaction boundary (topology.Store); the fake's Transaction runs (failing it, or holding after it commits) and
// opens the transaction on its database. fn writes through the pgx.Tx it gets; a store call or type assertion in fn
// goes through the Service's store, this override, so it still reaches the fake's other methods. As when the fake
// embedded the database, its Transaction sees neither TransactionContext nor a transaction a db method opens itself.
func (o DBOverride) Transaction(ctx context.Context, fn func(pgx.Tx) error) error {
	if f, ok := o.over.(interface {
		Transaction(context.Context, func(pgx.Tx) error) error
	}); ok {
		return f.Transaction(ctx, fn)
	}
	return o.DB.Transaction(ctx, fn)
}

func (o DBOverride) UnlinkTaskBriefTodo(ctx context.Context, todoID string) error {
	if f, ok := o.over.(interface {
		UnlinkTaskBriefTodo(context.Context, string) error
	}); ok {
		return f.UnlinkTaskBriefTodo(ctx, todoID)
	}
	return o.DB.UnlinkTaskBriefTodo(ctx, todoID)
}

func (o DBOverride) UpdateTodo(ctx context.Context, id string, title *string, notes *string, done *bool, updatedAt time.Time) (*db.TodoRow, error) {
	if f, ok := o.over.(interface {
		UpdateTodo(context.Context, string, *string, *string, *bool, time.Time) (*db.TodoRow, error)
	}); ok {
		return f.UpdateTodo(ctx, id, title, notes, done, updatedAt)
	}
	return o.DB.UpdateTodo(ctx, id, title, notes, done, updatedAt)
}

func (o DBOverride) UpdateTodoAgentSnapshot(ctx context.Context, machineID string, sessionID string, title string, startError string) error {
	if f, ok := o.over.(interface {
		UpdateTodoAgentSnapshot(context.Context, string, string, string, string) error
	}); ok {
		return f.UpdateTodoAgentSnapshot(ctx, machineID, sessionID, title, startError)
	}
	return o.DB.UpdateTodoAgentSnapshot(ctx, machineID, sessionID, title, startError)
}

func (o DBOverride) UseTodoState(machine db.TodoStateMachine) {
	if f, ok := o.over.(interface {
		UseTodoState(db.TodoStateMachine)
	}); ok {
		f.UseTodoState(machine)
		return
	}
	o.DB.UseTodoState(machine)
}

func (o RepoOverride) CreateTaskPlan(ctx context.Context, p db.TaskPlanRow) error {
	if f, ok := o.over.(interface {
		CreateTaskPlan(context.Context, db.TaskPlanRow) error
	}); ok {
		return f.CreateTaskPlan(ctx, p)
	}
	return o.Store.CreateTaskPlan(ctx, p)
}

func (o RepoOverride) FeedConversations(ctx context.Context, refs []string, kinds []string) (map[string][]string, error) {
	if f, ok := o.over.(interface {
		FeedConversations(context.Context, []string, []string) (map[string][]string, error)
	}); ok {
		return f.FeedConversations(ctx, refs, kinds)
	}
	return o.Store.FeedConversations(ctx, refs, kinds)
}

func (o RepoOverride) FinishTodoCategoryAI(ctx context.Context, id string, attempt string, categoryID assistantwire.TodoCategoryID, revision int64) (bool, error) {
	if f, ok := o.over.(interface {
		FinishTodoCategoryAI(context.Context, string, string, assistantwire.TodoCategoryID, int64) (bool, error)
	}); ok {
		return f.FinishTodoCategoryAI(ctx, id, attempt, categoryID, revision)
	}
	return o.Store.FinishTodoCategoryAI(ctx, id, attempt, categoryID, revision)
}

func (o RepoOverride) ImportTodoRepositoryLinks(ctx context.Context, id string, urls []string, source string) (repository.TaskSet, bool, error) {
	if f, ok := o.over.(interface {
		ImportTodoRepositoryLinks(context.Context, string, []string, string) (repository.TaskSet, bool, error)
	}); ok {
		return f.ImportTodoRepositoryLinks(ctx, id, urls, source)
	}
	return o.Store.ImportTodoRepositoryLinks(ctx, id, urls, source)
}

func (o RepoOverride) LinkTodoAgentForPlanTask(ctx context.Context, todoID string, machineID string, sessionID string, title string, cwd string, agent string, startError string, source string, via string, allowDone bool, linkedAt time.Time, planID string, index int, attemptKey string, runs ...*db.TodoRun) ([]string, error) {
	if f, ok := o.over.(interface {
		LinkTodoAgentForPlanTask(context.Context, string, string, string, string, string, string, string, string, string, bool, time.Time, string, int, string, ...*db.TodoRun) ([]string, error)
	}); ok {
		return f.LinkTodoAgentForPlanTask(ctx, todoID, machineID, sessionID, title, cwd, agent, startError, source, via, allowDone, linkedAt, planID, index, attemptKey, runs...)
	}
	return o.Store.LinkTodoAgentForPlanTask(ctx, todoID, machineID, sessionID, title, cwd, agent, startError, source, via, allowDone, linkedAt, planID, index, attemptKey, runs...)
}

func (o RepoOverride) LinkTodoAgentWithSource(ctx context.Context, todoID string, machineID string, sessionID string, title string, cwd string, agent string, startError string, source string, via string, linkedAt time.Time, runs ...*db.TodoRun) ([]string, error) {
	if f, ok := o.over.(interface {
		LinkTodoAgentWithSource(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error)
	}); ok {
		return f.LinkTodoAgentWithSource(ctx, todoID, machineID, sessionID, title, cwd, agent, startError, source, via, linkedAt, runs...)
	}
	return o.Store.LinkTodoAgentWithSource(ctx, todoID, machineID, sessionID, title, cwd, agent, startError, source, via, linkedAt, runs...)
}

func (o RepoOverride) ListTodoReadinessBlockers(ctx context.Context, todoIDs []string) ([]db.TodoBlockerRow, error) {
	if f, ok := o.over.(interface {
		ListTodoReadinessBlockers(context.Context, []string) ([]db.TodoBlockerRow, error)
	}); ok {
		return f.ListTodoReadinessBlockers(ctx, todoIDs)
	}
	return o.Store.ListTodoReadinessBlockers(ctx, todoIDs)
}

func (o RepoOverride) ListTodoStates(ctx context.Context, ids []string) (map[string]db.TodoStateRow, error) {
	if f, ok := o.over.(interface {
		ListTodoStates(context.Context, []string) (map[string]db.TodoStateRow, error)
	}); ok {
		return f.ListTodoStates(ctx, ids)
	}
	return o.Store.ListTodoStates(ctx, ids)
}

func (o RepoOverride) ListTodos(ctx context.Context) ([]db.TodoRow, error) {
	if f, ok := o.over.(interface {
		ListTodos(context.Context) ([]db.TodoRow, error)
	}); ok {
		return f.ListTodos(ctx)
	}
	return o.Store.ListTodos(ctx)
}

func (o RepoOverride) NoteConversationSpaces(ctx context.Context, rows []db.ConversationSpace) error {
	if f, ok := o.over.(interface {
		NoteConversationSpaces(context.Context, []db.ConversationSpace) error
	}); ok {
		return f.NoteConversationSpaces(ctx, rows)
	}
	return o.Store.NoteConversationSpaces(ctx, rows)
}

func (o RepoOverride) PersonalTodoTaskIDs(ctx context.Context, ids []string) (map[string][]string, error) {
	if f, ok := o.over.(interface {
		PersonalTodoTaskIDs(context.Context, []string) (map[string][]string, error)
	}); ok {
		return f.PersonalTodoTaskIDs(ctx, ids)
	}
	return o.Store.PersonalTodoTaskIDs(ctx, ids)
}

func (o RepoOverride) PutTodoSupervision(ctx context.Context, r db.TodoSupervisionRow) error {
	if f, ok := o.over.(interface {
		PutTodoSupervision(context.Context, db.TodoSupervisionRow) error
	}); ok {
		return f.PutTodoSupervision(ctx, r)
	}
	return o.Store.PutTodoSupervision(ctx, r)
}

func (o RepoOverride) RecordPersonalTodoHandoff(ctx context.Context, id string, op string, at time.Time, limit int) (bool, error) {
	if f, ok := o.over.(interface {
		RecordPersonalTodoHandoff(context.Context, string, string, time.Time, int) (bool, error)
	}); ok {
		return f.RecordPersonalTodoHandoff(ctx, id, op, at, limit)
	}
	return o.Store.RecordPersonalTodoHandoff(ctx, id, op, at, limit)
}

func (o RepoOverride) StartedTaskPlansForTodo(ctx context.Context, todoID string) ([]db.TaskPlanRow, error) {
	if f, ok := o.over.(interface {
		StartedTaskPlansForTodo(context.Context, string) ([]db.TaskPlanRow, error)
	}); ok {
		return f.StartedTaskPlansForTodo(ctx, todoID)
	}
	return o.Store.StartedTaskPlansForTodo(ctx, todoID)
}

func (o RepoOverride) TaskPlansMadeSince(ctx context.Context, since time.Time) ([]db.TaskPlanRow, error) {
	if f, ok := o.over.(interface {
		TaskPlansMadeSince(context.Context, time.Time) ([]db.TaskPlanRow, error)
	}); ok {
		return f.TaskPlansMadeSince(ctx, since)
	}
	return o.Store.TaskPlansMadeSince(ctx, since)
}

func (o RepoOverride) TaskPlansMadeSinceWindow(ctx context.Context, since time.Time, limit int) ([]db.TaskPlanRow, error) {
	if f, ok := o.over.(interface {
		TaskPlansMadeSinceWindow(context.Context, time.Time, int) ([]db.TaskPlanRow, error)
	}); ok {
		return f.TaskPlansMadeSinceWindow(ctx, since, limit)
	}
	return o.Store.TaskPlansMadeSinceWindow(ctx, since, limit)
}

func (o RepoOverride) TodoRepositories(ctx context.Context, id string) (repository.TaskSet, error) {
	if f, ok := o.over.(interface {
		TodoRepositories(context.Context, string) (repository.TaskSet, error)
	}); ok {
		return f.TodoRepositories(ctx, id)
	}
	return o.Store.TodoRepositories(ctx, id)
}

// WaitErrStore is a DBOverride fake that simulates a store outage on supervision writes, turn-execution checks,
// and settings reads/writes while treating conversations as non-deleted.
type WaitErrStore struct{}

func (WaitErrStore) PutTodoSupervision(context.Context, db.TodoSupervisionRow) error {
	return errors.New("injected supervision write failure")
}

func (WaitErrStore) ConversationDeletion(context.Context, string, string) (json.RawMessage, bool, error) {
	return nil, false, nil
}

func (WaitErrStore) TurnExecutionExists(context.Context, string, string, string) (bool, error) {
	return false, errors.New("injected store outage")
}

func (WaitErrStore) Setting(context.Context, string, any) (bool, error) {
	return false, errors.New("injected store outage")
}

func (WaitErrStore) PutSetting(context.Context, string, any) error {
	return errors.New("injected store outage")
}
