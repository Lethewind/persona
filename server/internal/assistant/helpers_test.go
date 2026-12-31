package assistant

import (
	"context"
	"errors"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/update"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/rpc"
)

// assertReadonlyUnsupported asserts err is the coded read-only fail-closed refusal
// keepFeed puts one item in conversation's feed, as the manager does.
func keepFeed(t testing.TB, s *Service, conversation, kind, ref string, body any, at time.Time) assistantwire.FeedItem {
	t.Helper()
	it, err := s.appendFeedAt(t.Context(), conversation, kind, ref, body, at)
	if err != nil {
		t.Fatal(err)
	}
	return it
}

// (rpc.Error code "readonly_unsupported") from the unified capability resolve.
func assertReadonlyUnsupported(t *testing.T, err error) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "readonly_unsupported" {
		t.Fatalf("want readonly_unsupported, got %v", err)
	}
}

// Shortcuts the tests use into the assistant's own code paths, with the defaults a test wants. Production calls the
// functions underneath (triage, replyInboxFrom, linkTaskFor, acceptTry, inboxAgentFor) with its own arguments.

// len is how many cards have a lock kept.
func (c *cardLocks) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}

// waiting is how many hold or wait on card id's lock.
func (c *cardLocks) waiting(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if l := c.m[id]; l != nil {
		return l.n
	}
	return 0
}

// triageOne is triage reporting only whether it changed the item.
func (s *Service) triageOne(ctx context.Context, it *record.InboxItem) bool {
	return s.triage(ctx, s.inboxRef(it)) != nil
}

// replyInbox is replyInboxFrom from the app with a derived send id.
func (s *Service) replyInbox(ctx context.Context, id, text string, changes ...DocChange) (record.InboxItem, error) {
	return s.replyInboxAs(ctx, id, text, "", changes...)
}

// replyInboxAs is the app's direct /reply route (not a message card).
func (s *Service) replyInboxAs(ctx context.Context, id, text, clientID string, changes ...DocChange) (record.InboxItem, error) {
	return s.replyInboxDoMode(ctx, id, text, clientID, false, true, true, changes...)
}

// linkTask is linkTaskFor on an item with no write pending.
func (s *Service) linkTask(ctx context.Context, it *record.InboxItem, tasks []prompts.InboxTask) bool {
	return s.linkTaskFor(ctx, s.inboxRef(it), tasks, nil)
}

// accepted is acceptTry without the error.
func (s *Service) accepted(ctx context.Context, id, card string) bool {
	ok, _ := s.acceptTry(ctx, id, card)
	return ok.taken
}

// agentArchiveChanges is when each of machine's archive records last changed, by session id. A later archive/restore
// supersedes an older delete tombstone. A subsequent explicit delete still works, without a non-atomic write to two
// settings keys.
func (svc *Service) agentArchiveChanges(machine string) map[string]time.Time {
	out := map[string]time.Time{}
	defer svc.agentArchives.snapshot.Read()()
	records := svc.agentArchives.snapshot.Load()
	if records == nil {
		return out
	}
	for _, rec := range *records {
		if rec.Session.MachineID == machine {
			out[rec.Session.SessionID] = rec.ChangedAt
		}
	}
	return out
}

// inboxAgentPrompt is the AI twin's first message for an item (prompts/inbox/agent.md).
func (b *inboxBook) inboxAgentPrompt(it *record.InboxItem, owner string, kbc *prompts.KBContext) string {
	return b.inboxAgentPromptFor(it, owner, kbc, nil, 1, time.UTC)
}

// inboxAgentPromptFor is inboxAgentPrompt for an item about one of the user's tasks (linked: its progress).
// larkDefault is lark.account: the Feishu account lark_messages reads unless the prompt names another.
// loc: the user's time zone, which the chain's times are read in.
func (b *inboxBook) inboxAgentPromptFor(it *record.InboxItem, owner string, kbc *prompts.KBContext, linked *prompts.InboxTask, larkDefault int, loc *time.Location) string {
	a := b.sorter.AgentFor(it, owner, linked, larkDefault, loc, answerLanguage(string(b.UserLang())))
	a.KB = kbc
	return prompts.RenderInboxAgent(a)
}

// waitWorkEvents returns once the events recorded so far are in the store (or failed): what reads the stats right
// after acting sees them. The caller must know nothing else is recording events meanwhile (no Run,
// no triage goroutine from workTick), as a WaitGroup's Add from zero must not race its Wait.
func (s *Service) waitWorkEvents() { s.work.eventWrites.Wait() }

// withKnowledge gives s, a Service a test built as a literal, the knowledge component and the Inbox's book New gives
// every Service, with no knowledge base: a literal's knowledge field is nil.
func withKnowledge(s *Service) *Service {
	s.inbox.assemble(inboxHost{s})
	s.knowledge = newKnowledge(s, nil)
	return s
}

const (
	deployedCommitsName   = update.DeployedCommitsName
	deployedCommitsHeader = update.DeployedCommitsHeader
)

// linkedPRItem is a GitHub PR thread linked to task todo, a new comment just received.
func linkedPRItem(s *Service, todo, last, preview string) *record.InboxItem {
	if todo != "" { // its task delivers the PR: only a delivered PR's thread reaches a task
		s.setTaskStage(context.Background(), todo, "review", linkedPRURL)
	}
	b := &s.inbox
	b.Hold()
	defer b.Release()
	it := &record.InboxItem{ID: "github:pr12", Source: "github", Kind: "author", Title: "fix: login crash", Sender: "maintainer",
		UpdatedAt: time.Now(), Connector: &InboxConnector{Thread: "example/repo#12", URL: linkedPRURL},
		Agent: &record.InboxAgent{State: record.AgentQueued, TodoID: todo}}
	receive(b, it, last, preview, 1)
	return it
}

// reloadTestTurnsLedger is the ledger as a manager started again reads it from the store.
func reloadTestTurnsLedger(s *Service) *turns.Ledger {
	return s.newTurnLedger(func() roundbind.RoundStore { return s.store() })
}

// replaceLedgerWithDoc rewrites the ledger and has s read it again. A service with no store gets one for it, with the
// turns it had in memory.
func replaceLedgerWithDoc(t *testing.T, s *Service, mutate func(*turns.TaskTurnsDoc)) {
	t.Helper()
	ctx := context.Background()
	ids, _ := s.tasks.turns.PruneCandidates(ctx) // read, and kept for the first time
	st, doc := s.store(), turns.TaskTurnsDoc{Turns: map[string]turns.TaskTurn{}}
	if st != nil {
		doc = ledgerDocForTest(t, s)
	} else {
		st = &memStore{}
		for _, id := range ids {
			if e, ok, _ := s.tasks.turns.Lookup(ctx, id); ok {
				doc.Turns[id] = e
			}
		}
	}
	mutate(&doc)
	if err := st.PutSetting(ctx, turns.Key, doc); err != nil {
		t.Fatalf("write task turns ledger: %v", err)
	}
	s.tasks.turns = s.newTurnLedger(func() roundbind.RoundStore { return st })
	if _, _, ok := s.tasks.turns.Lookup(ctx, ""); !ok {
		t.Fatal("the rewritten ledger could not be read")
	}
}

// ledgerDocForTest is the ledger as the store has it; a missing or unreadable one fails the test.
func ledgerDocForTest(t *testing.T, s *Service) (doc turns.TaskTurnsDoc) {
	t.Helper()
	if s.store() == nil {
		t.Fatal("this service keeps its ledger in memory")
	}
	if found, err := s.store().Setting(context.Background(), turns.Key, &doc); err != nil || !found {
		t.Fatalf("read task turns ledger: found=%v, %v", found, err)
	}
	return doc
}
