package node

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/node/mcpcatalog"
	"github.com/nwverse/persona/server/internal/sessionexec/assistant"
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
	seen := n.ctxSent[id]
	full := seen == nil
	history := seen
	if full && n.ctxOpenTodoIndex[id] != "" {
		history = map[string]string{openTodoIndexKey: n.ctxOpenTodoIndex[id]}
	}
	n.mu.Unlock()
	block, next := contextDeltaMode(history, full, c.Text)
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
	return block, func() {
		n.state.update(id, func(v *sessionState) bool {
			changed := false
			if c.Recovery != "" && c.RecoveryID != "" && v.RecoveryPending == c.RecoveryID {
				v.RecoveryPending = ""
				changed = true
			}
			if !v.AwaitingFirstMessage {
				return changed
			}
			v.AwaitingFirstMessage = false
			return true
		})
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
		if n.ctxSent == nil {
			n.ctxSent = map[string]map[string]string{}
		}
		n.ctxSent[id] = next
		if index := next[openTodoIndexKey]; index != "" {
			if n.ctxOpenTodoIndex == nil {
				n.ctxOpenTodoIndex = map[string]string{}
			}
			n.ctxOpenTodoIndex[id] = index
		} else {
			delete(n.ctxOpenTodoIndex, id)
		}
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

// contextCompacted forgets what conversation id has seen: its old blocks were summarized away.
func (n *Node) contextCompacted(id string) {
	n.state.update(id, func(v *sessionState) bool {
		if v.RecoveryHookPending {
			v.RecoveryHookPending = false
			return true
		}
		v.RecoveryPending = newUUID()
		return true
	})
	n.mu.Lock()
	delete(n.ctxSent, id)
	// ctxOpenTodoIndex survives only to compare the next full block's index; it is not context the model still has.
	n.mu.Unlock()
	n.forgetFallback(id)     // the refused turns are summarized away: its own model again (#3788)
	n.clearModelRecovery(id) // the temporary switch ended with the refused turns (#7824)
}

// toolsAtStart notes the tools a conversation's process started with (claude's init) and says so when they differ
// from its last start: the tool definitions come before the history in every request, so a different set (a tool
// added or gone: a deploy, another phone's tools) writes the whole conversation again, like a different system
// prompt would. Measured 2026-11-01: one MCP tool fewer, 0 of 275K tokens read from the cache; the same tools with
// their schema keys in another order, all of it read.
func (n *Node) toolsAtStart(id string, tools []string, eligible bool) {
	if n.missingPersonaMCP.Observe(id, tools, eligible) {
		n.logf("assistant %s: event=missing_persona_mcp persona_tools=0 action=rebuild_on_idle", short(id))
	}
	tools = slices.Sorted(slices.Values(tools))
	n.mu.Lock()
	if n.ctxTools == nil {
		n.ctxTools = map[string][]string{}
	}
	before, known := n.ctxTools[id]
	n.ctxTools[id] = tools
	n.mu.Unlock()
	if !known || slices.Equal(before, tools) {
		return
	}
	added, gone := mcpcatalog.DiffTools(before, tools)
	n.logger.Printf("assistant %s: tools changed since its last start (+%v -%v): its prompt cache starts over", short(id), added, gone)
}

// contextAnswer is the hub's assistant.context answer (assistantwire.ContextResult).
type contextAnswer struct {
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
	return n.assistantContextFor(id, "")
}

// assistantContextFor is assistantContext with the current turn's user text (capped to 4 KiB) so the hub can attach
// entity-triggered local memory for the main conversation without waiting on any model.
func (n *Node) assistantContextFor(id, query string) contextAnswer {
	return n.assistantContextForCwd(id, "", query)
}

// assistantContextForCwd is assistantContextFor with the conversation's launch directory cwd (falling back to persisted
// session state when cwd is empty) so a new space conversation gets its space context on the very first turn, before
// assistant.send returns or sessions.changed publishes the session (#17557).
func (n *Node) assistantContextForCwd(id, cwd, query string) contextAnswer {
	if n.peer == nil {
		return contextAnswer{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	st, _ := n.state.get(id)
	res := contextAnswer{requested: true, requestedRecoveryID: st.RecoveryPending}
	params := map[string]any{"session_id": id, "recovery_id": st.RecoveryPending, "prepare_recovery": true}
	if st.RecoveryPending != "" {
		params["checkpoint"] = compaction.Recovery(n.dir, id, st.CompactProfile, st.DiscussionLedger)
	}
	if dir := cmp.Or(strings.TrimSpace(cwd), strings.TrimSpace(st.Cwd)); dir != "" {
		params["cwd"] = dir
	}
	if q := strings.TrimSpace(query); q != "" {
		if len(q) > 4096 {
			q = q[:4096]
			for len(q) > 0 && !utf8.ValidString(q) {
				q = q[:len(q)-1]
			}
		}
		params["query"] = q
	}
	if err := n.peer.Call(ctx, "assistant.context", params, &res); err != nil {
		n.logger.Printf("assistant context: %v", err)
		return contextAnswer{requested: true, requestedRecoveryID: st.RecoveryPending}
	}
	if res.CompactInstructions != nil {
		n.state.update(id, func(v *sessionState) bool {
			if v.CompactProfile == res.CompactProfile && v.CompactInstructions == *res.CompactInstructions {
				return false
			}
			v.CompactProfile, v.CompactInstructions = res.CompactProfile, *res.CompactInstructions
			return true
		})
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

// Snapshot context-delta rules live in the node-free sessionexec/assistant core
// (W10-1d3). These root identifiers keep the Node delivery path and the
// white-box tests that exercise turnContext's per-conversation state unchanged.

type snapshotSection struct {
	key  string
	text string
}

func snapshotSections(text string) []snapshotSection {
	in := assistant.SnapshotSections(text)
	out := make([]snapshotSection, len(in))
	for i, s := range in {
		out[i] = snapshotSection{key: s.Key, text: s.Text}
	}
	return out
}

func sectionKey(line string) string { return assistant.SectionKey(line) }

func sectionRows(text string) (string, []string) { return assistant.SectionRowsText(text) }

func snapshotRowIDs(key, text string) (head string, rows, ids []string, ok bool) {
	return assistant.SnapshotRowIDs(key, text)
}

func inlineItems(text string, id func(string) string) (head string, items map[string]string, ids []string, ok bool) {
	return assistant.InlineItems(text, id)
}

func inlineTodo(item string) string { return assistant.InlineTodo(item) }

var inlineIDs = map[string]func(string) string{
	assistant.OpenTodoIndexKey: inlineTodo,
}

var rowIDs = assistant.RowIDMap()

func contextDelta(seen map[string]string, snapshot string) (string, map[string]string) {
	return assistant.ContextDelta(seen, snapshot)
}

func contextDeltaMode(seen map[string]string, full bool, snapshot string) (string, map[string]string) {
	return assistant.ContextDeltaMode(seen, full, snapshot)
}

const (
	timeSection                    = assistant.TimeSection
	knowledgeSection               = assistant.KnowledgeSection
	chineseTopicsSection           = assistant.ChineseTopicsSection
	englishTopicsSection           = assistant.EnglishTopicsSection
	japaneseTopicsSection          = assistant.JapaneseTopicsSection
	chineseLeaderDecisionsSection  = assistant.ChineseLeaderDecisionsSection
	englishLeaderDecisionsSection  = assistant.EnglishLeaderDecisionsSection
	japaneseLeaderDecisionsSection = assistant.JapaneseLeaderDecisionsSection
	quotaSection                   = assistant.QuotaSection
	listMark                       = assistant.ListMark
	openTodoIndexKey               = assistant.OpenTodoIndexKey
	topicTrailerID                 = assistant.TopicTrailerID
)
