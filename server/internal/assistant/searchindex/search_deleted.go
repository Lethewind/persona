package searchindex

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/proto"
)

// The index mirrors transcript words, unlike saved task briefs and knowledge.
// A durable tombstone is already committed before this cleanup; retries must
// finish it too. Index writes hold the conversation write guard's read side until their DB commit.
func (c *Component) dropSearchIndex(ctx context.Context, st searchStore, machine, id string) error {
	if st != nil {
		ctx, cancel := context.WithTimeout(ctx, searchCallTimeout)
		defer cancel()
		if err := st.DropSearchConversation(ctx, machine, id); err != nil {
			return err
		}
	}
	k := searchKey{machine, id}
	c.search.mu.Lock()
	delete(c.search.cursors, k)
	delete(c.search.prefix, k)
	c.search.deleteVerifyLocked(k)
	delete(c.search.frozen, k)
	delete(c.search.readRev, k)
	delete(c.search.missingRev, k)
	delete(c.search.readAt, k)
	delete(c.search.retry, k)
	c.search.clearRefusal(k)
	delete(c.search.gone, k)
	c.search.mu.Unlock()
	return nil
}

// Drop takes a deleted conversation out of the index, in the database and in memory.
func (c *Component) Drop(ctx context.Context, machine, id string) error {
	return c.dropSearchIndex(ctx, c.searchDB(), machine, id)
}

func (s *Component) writeSearchAnswer(ctx context.Context, w http.ResponseWriter, answer searchAnswer) {
	// Database reads happen before this fence. The bus recorder buffers the
	// final response, so no client/network stream holds this manager lock.
	s.host.DeletionFence().Lock()
	defer s.host.DeletionFence().Unlock()
	allowed := map[searchKey]bool{}
	var remaining []proto.Session
	for _, c := range answer.candidates {
		deleted, err := s.host.ConversationDeleted(ctx, c.MachineID, c.SessionID)
		if err != nil {
			apierr.Call(w, err)
			return
		}
		if !deleted {
			allowed[searchKey{c.MachineID, c.SessionID}] = true
			remaining = append(remaining, c)
		}
	}
	kept := answer.Results[:0]
	for _, r := range answer.Results {
		if allowed[searchKey{r.MachineID, r.SessionID}] {
			kept = append(kept, r)
		}
	}
	answer.Results = kept
	answer.Indexed.Total = len(remaining)
	answer.Indexed.Done = s.searchProgress(remaining)
	answer.Partial = answer.Partial || answer.Indexed.Done < answer.Indexed.Total
	apierr.WriteJSON(w, answer)
}
