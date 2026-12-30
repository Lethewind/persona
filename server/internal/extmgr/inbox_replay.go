package extmgr

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

func (h *Manager) replayLarkInbox(ctx context.Context, in assistantwire.InboxLarkReplay) (retErr error) {
	started := time.Now()
	raw, _ := json.Marshal(in)
	sum := sha256.Sum256(raw)
	key := fmt.Sprintf("%x/%d", sum[:8], started.UnixNano())
	stage, completed := "waiting", false
	h.logf("inbox replay %s: begin", key)
	defer func() {
		outcome := "failed"
		if completed && retErr == nil {
			outcome = "complete"
		}
		h.logf("inbox replay %s: %s stage=%s elapsed_ms=%d", key, outcome, stage, time.Since(started).Milliseconds())
	}()
	h.inbox.init()
	if err := h.inbox.lock(ctx); err != nil {
		return err
	}
	defer h.inbox.unlock()
	stage = "prepare"
	if !h.assistantUp() {
		return errAssistantOffline
	}
	// A recovery must not pull any earlier, held round into this exact-ID request.
	if h.inbox.held.Load() != nil {
		return fmt.Errorf("an earlier Inbox round is pending; retry after it is delivered")
	}
	sourceID, c, replay, err := h.connectors.InboxReplayProvider(ctx)
	if err != nil {
		return err
	}
	stage = "read"
	things, err := replay.ReplayMessages(ctx, string(in.ChatID), in.Start, in.End, in.MessageIDs)
	if err != nil {
		return err
	}
	h.vetThings(c, things)
	src := assistantwire.InboxSource{ID: sourceID, Name: connector.DisplayName(ctx, c), Things: things}
	withAbilities(&src, c)
	round := assistantwire.InboxRound{Epoch: h.inbox.epoch, Seq: h.inbox.seq.Add(1), Round: assistantwire.RoundPoll,
		Replay: true, Sources: []assistantwire.InboxSource{src}}
	stage = "apply"
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), inboxRoundWait)
	defer cancel()
	err = h.callAssistant(cctx, assistantwire.MethodInboxCollected, round, nil)
	completed = err == nil
	if completed {
		h.inbox.told.Store(false)
	}
	// Exact recovery neither discharges a full round nor enters its automatic held-round retry.
	return err
}
