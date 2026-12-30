package node

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/node/mcpcatalog"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// The assistant's live snapshot (the time, agents waiting, unread chats, today's meetings…) goes at the start of each
// message, in a <persona-context> block, not into the system prompt (docs/assistant/assistant.md "Live snapshots and prefix caching"). The prompt cache
// is a prefix: the system prompt comes before the whole conversation, so a system prompt that differs from one start
// to the next would make every request after a restart write the entire history again. Claude Code (2.1.314) keeps a
// resumed conversation on the system prompt it was first started with instead, so the snapshot there was the one
// from the conversation's first day.
//
// Only what changed since the conversation last got it is sent (the time always): what it has seen is kept per
// conversation in memory and forgotten when it is compacted, which summarizes the old blocks away. A node restart
// forgets it too, and the next message carries the whole snapshot again.
//
// A changed section is sent whole unless its rows can be matched (rowIDs): of those only the rows that are new or
// changed go out, with the identities of the rows that are gone (#9078). One task's row changes on
// almost every message, and its siblings were most of what a conversation was told again.

// turnContext is the context for conversation id's next message from the hub's answer (assistantContext): the
// <persona-context> block, then the <persona-view-errors> one when its last replies drew rich views that failed their
// check. commit, called once the message is on its way, records the snapshot as seen and acks the view errors (the
// hub keeps them until then: a message that fails to go out leaves them for the next one).
func (n *Node) turnContext(id string, c contextAnswer) (block string, commit func()) {
	// A snapshot may have been prefetched before idle-aware compaction completed.
	if st, ok := n.state.get(id); ok && st.RecoveryPending != "" && c.requested && st.RecoveryPending != c.requestedRecoveryID && n.peer != nil {
		c = n.assistantContext(id)
	}
	n.mu.Lock()
	seen, openIndex := n.ctxSent[id], n.assistantState.ctxOpenTodoIndex[id]
	n.mu.Unlock()
	block, next, _ := assistant.DeliveryBlock(seen, openIndex, c.Text)
	snapshot := block != ""
	st, _ := n.state.get(id)
	if c.RecoveryID == "" || st.RecoveryPending != c.RecoveryID {
		c.Recovery, c.RecoveryID = "", ""
	}
	if c.Recovery != "" {
		block = strings.TrimSpace(block + "\n\n" + c.Recovery)
	}
	if c.ViewErrors != "" {
		block = strings.TrimSpace(block + "\n" + c.ViewErrors)
	}
	scope := id
	if c.clientMsgID != "" {
		scope, _, _, _ = n.runtimeEchoOrigin(id)
	}
	return block, func() {
		if c.clientMsgID != "" {
			n.echoes.RecordMemory(scope, c.clientMsgID, c.MemoryInjections, time.Now())
		}
		n.state.contextDelivered(id, c.Recovery, c.RecoveryID)
		if len(c.Receipts) > 0 {
			n.ackViewErrors(id, c.Receipts)
		}
		if c.Revision > 0 {
			n.mu.Lock()
			if n.ctxRev == nil {
				n.ctxRev = map[string]int64{}
			}
			n.ctxRev[id] = c.Revision
			n.mu.Unlock()
		}
		if !snapshot {
			return
		}
		n.mu.Lock()
		n.ctxSent, n.assistantState.ctxOpenTodoIndex = assistant.CommitDelivery(n.ctxSent, n.assistantState.ctxOpenTodoIndex, id, next)
		n.mu.Unlock()
	}
}

// contextOlder says whether answer was read by the hub before the snapshot the last message to conversation id carried.
// Sends to one conversation overlap (each asks for its context before it waits for the conversation's turn), so the
// answer for the one that goes second can be the one read first: sent as it is, it would bring back what the first
// already took away (a notification aged out of the recently notified line) and the next message would remove it
// again. The caller asks the hub once more instead, which the hub numbers later than anything it answered before.
func (n *Node) contextOlder(id string, answer contextAnswer) bool {
	if answer.Revision <= 0 {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return answer.Revision < n.ctxRev[id]
}

// contextCompacted forgets what conversation id has seen: its old blocks were summarized away,
// and marks its frozen opening record for replacement on the next start/resume/send.
func (n *Node) contextCompacted(id string) {
	n.state.contextCompacted(id, newUUID)
	n.mu.Lock()
	delete(n.ctxSent, id)
	p := n.processes.Session(id)
	// ctxOpenTodoIndex survives only to compare the next full block's index; it is not context the model still has.
	n.mu.Unlock()
	if p != nil {
		p.SupervisionForgotten()
	}
	n.processes.ForgetHold(id)                // the refused turns are summarized away: its own model again (#3788)
	n.processes.ClearMark(markRecords{n}, id) // the temporary switch ended with the refused turns (#7824)
}

// toolsAtStart notes the tools a conversation's process started with (claude's init) and says so when they differ
// from its last start: the tool definitions come before the history in every request, so a different set (a tool
// added or gone: a deploy, another phone's tools) writes the whole conversation again, like a different system
// prompt would. Measured 2026-11-01: one MCP tool fewer, 0 of 275K tokens read from the cache; the same tools with
// their schema keys in another order, all of it read.
func (n *Node) toolsAtStart(id string, tools []string, eligible, space bool) string {
	notice := n.missingPersonaMCP.ObserveStart(id, tools, eligible, space, n.logf)
	n.mu.Lock()
	added, gone := mcpcatalog.SwapTools(&n.assistantState.ctxTools, id, tools)
	n.mu.Unlock()
	if len(added)+len(gone) > 0 {
		n.logger.Printf("assistant %s: tool catalog attribution event=catalog_change added_count=%d gone_count=%d added=%v gone=%v: its prompt cache starts over", short(id), len(added), len(gone), added, gone)
	}
	return notice
}

// contextAnswer is the hub's assistant.context answer (assistantwire.ContextResult).
type contextAnswer struct {
	clientMsgID      string
	MemoryInjections proto.TurnMemoryInjections `json:"memory_injections,omitempty"`
	// Local request provenance: intentionally empty guest/public input must never trigger a context fetch.
	requested           bool
	requestedRecoveryID string
	RecoveryID          string                       `json:"recovery_id,omitempty"`
	Recovery            string                       `json:"recovery,omitempty"`
	CompactProfile      compaction.CompactionProfile `json:"compact_profile,omitzero"`
	CompactInstructions *string                      `json:"compact_instructions,omitempty"` // nil = omitted by an older/recovery hub
	Text                string                       `json:"text"`
	Revision            int64                        `json:"revision,omitempty"` // the hub's order of its snapshots (assistantwire.ContextResult)
	ViewErrors          string                       `json:"view_errors"`
	Receipts            json.RawMessage              `json:"view_error_receipts"`
}

// assistantContext asks the hub for the live snapshot (prompts.AssistantContext) and the view errors to report. The
// hub answers from what it read lately and waits only briefly for a new read, so this doesn't hold the message up.
func (n *Node) assistantContext(id string) contextAnswer {
	return n.assistantContextForCwd(context.Background(), id, "", "", "")
}

// Pass the source separately from the query, including on a stale snapshot retry.
// The launch directory supplies space context before sessions.changed publishes it (#17557).
func (n *Node) assistantContextForCwd(turn context.Context, id, cwd, query, clientMsgID string) contextAnswer {
	if n.peer == nil {
		return contextAnswer{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	st, _ := n.state.get(id)
	res := contextAnswer{requested: true, requestedRecoveryID: st.RecoveryPending}
	params := map[string]any{"session_id": id, "recovery_id": st.RecoveryPending, "prepare_recovery": true}
	cid := strings.TrimSpace(clientMsgID)
	if cid != "" {
		params["client_msg_id"] = cid
	}
	kind := assistant.SourceKind(turn)
	if assistant.IsSupervision(turn) {
		kind = proto.SourceSupervision // Includes recovered supervision deliveries.
	}
	if kind != "" {
		params["message_source_kind"] = kind
	}
	if st.RecoveryPending != "" {
		params["checkpoint"] = compaction.Recovery(n.dir, id, st.CompactProfile, st.DiscussionLedger)
	}
	if dir := cmp.Or(strings.TrimSpace(cwd), strings.TrimSpace(st.Cwd)); dir != "" {
		params["cwd"] = dir
	}
	if q := strings.TrimSpace(query); q != "" {
		params["query"], _ = clipBytes(q, 4096)
	}
	if err := n.peer.Call(ctx, "assistant.context", params, &res); err != nil {
		n.logger.Printf("assistant context: %v", err)
		return contextAnswer{requested: true, requestedRecoveryID: st.RecoveryPending}
	}
	res.clientMsgID = cid
	if res.CompactInstructions != nil {
		n.state.saveCompactInstructions(id, res.CompactProfile, *res.CompactInstructions)
	}
	if string(res.Receipts) == "null" {
		res.Receipts = nil
	}
	return res
}

// ackViewErrors tells the hub the message carrying the view errors of receipts was delivered. The hub scopes it to
// this machine; a lost ack only means they are told again with the next message.
func (n *Node) ackViewErrors(id string, receipts json.RawMessage) {
	if n.peer == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := n.peer.Call(ctx, "assistant.context", map[string]any{"session_id": id, "ack": receipts}, nil); err != nil {
		n.logger.Printf("assistant view errors ack: %v", err)
	}
}
