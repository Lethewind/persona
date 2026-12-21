package assistant

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/rpc"
)

// assertReadonlyUnsupported asserts err is the coded read-only fail-closed refusal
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
func (s *Service) triageOne(ctx context.Context, it *InboxItem) bool { return s.triage(ctx, it) != nil }

// replyInbox is replyInboxFrom from the app with a derived send id.
func (s *Service) replyInbox(ctx context.Context, id, text string, changes ...DocChange) (InboxItem, error) {
	return s.replyInboxAs(ctx, id, text, "", changes...)
}

// replyInboxAs is the app's direct /reply route (not a message card).
func (s *Service) replyInboxAs(ctx context.Context, id, text, clientID string, changes ...DocChange) (InboxItem, error) {
	return s.replyInboxDoMode(ctx, id, text, clientID, false, true, true, changes...)
}

// linkTask is linkTaskFor on an item with no write pending.
func (s *Service) linkTask(ctx context.Context, it *InboxItem, tasks []prompts.InboxTask) bool {
	return s.linkTaskFor(ctx, it, tasks, nil)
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
func (b *inboxBook) inboxAgentPrompt(it *InboxItem, owner string, kbc *prompts.KBContext) string {
	return b.inboxAgentPromptFor(it, owner, kbc, nil, 1, time.UTC)
}

// inboxAgentPromptFor is inboxAgentPrompt for an item about one of the user's tasks (linked: its progress).
// larkDefault is lark.account: the Feishu account lark_messages reads unless the prompt names another.
// loc: the user's time zone, which the chain's times are read in.
func (b *inboxBook) inboxAgentPromptFor(it *InboxItem, owner string, kbc *prompts.KBContext, linked *prompts.InboxTask, larkDefault int, loc *time.Location) string {
	a := b.inboxAgentFor(it, owner, linked, larkDefault, loc)
	a.KB = kbc
	return prompts.RenderInboxAgent(a)
}

// waitWorkEvents returns once the events recorded so far are in the store (or failed): what reads the stats right
// after acting sees them. The caller must know nothing else is recording events meanwhile (no Run,
// no triage goroutine from workTick), as a WaitGroup's Add from zero must not race its Wait.
func (s *Service) waitWorkEvents() { s.work.eventWrites.Wait() }

// withKnowledge gives s, a Service a test built as a literal, the knowledge component New gives every Service, with
// no knowledge base: a literal's knowledge field is nil.
func withKnowledge(s *Service) *Service {
	s.knowledge = newKnowledge(s, nil)
	return s
}
