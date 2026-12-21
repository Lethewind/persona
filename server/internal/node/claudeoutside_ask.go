package node

import (
	"context"
	"os"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/claude"
	"github.com/nwverse/persona/server/internal/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Outside-Persona-terminal question cards (docs/integrations/claude-integration.md
// "Question cards outside Persona's terminals"). The transcript walk, cache
// driver, answer builder and card projection live in agentexec/claude
// (askflow_w9b.go); this file keeps the node process/peer/card drivers.

// outsideAskPrefix starts a clq_ card id; codex.answer tells it from a Codex card by it.
const outsideAskPrefix = claude.OutsideAskPrefix

// outsideAskCards lists the waiting outside Claude questions a phone can answer.
func (n *Node) outsideAskCards() []proto.Interaction {
	var out []proto.Interaction
	seen := map[string]bool{}
	for _, c := range n.liveClaudes() {
		if c.Status != "waiting" || seen[c.SessionID] || n.outsideSource(c) == "" || outsidePane(c) != "" {
			continue // status file first: almost no claude is waiting
		}
		if n.ccPluginPermissionsCapable(c.SessionID, c.pid) {
			continue // the plugin's native ix_ card owns the question
		}
		if p, has := peerOf(c); !has || !peerReachable(p) {
			continue // nothing could answer it from the phone: the row says to answer on the computer
		}
		seen[c.SessionID] = true
		if ix, ok := n.outsideAskCard(c); ok {
			out = append(out, ix)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

// outsideAskCacheEntry aliases the sink cache record so the codex card book map field is unchanged.
type outsideAskCacheEntry = claude.OutsideAskCacheEntry

// pendingOutsideAsk is the open AskUserQuestion call c waits on; the cache/read driver is in the sink.
func (n *Node) pendingOutsideAsk(c claudeProc) *proto.Item {
	return claude.PendingOutsideAsk(&n.cx.outsideAskCache, &n.cx.mu, c.SessionID, n.transcriptPath(c.SessionID), c.Status)
}

// outsideAskCard builds the card for c's open AskUserQuestion, false when a hook/plugin/dialog already owns it or the
// question cannot be one card.
func (n *Node) outsideAskCard(c claudeProc) (proto.Interaction, bool) {
	id := c.SessionID
	if n.ccPluginPermissionsCapable(id, c.pid) {
		return proto.Interaction{}, false
	}
	call := n.pendingOutsideAsk(c)
	if call == nil || n.activeAskTable().CoversAsk(id, call.ToolUseID) || n.ccPlugins.coversAsk(id, call.ToolUseID) {
		return proto.Interaction{}, false
	}
	var ix proto.Interaction
	if !questionInteraction(hookInput{ToolInput: hookwire.Payload(call.ToolInput)}, &ix) || proto.HasDuplicateQuestionText(ix.Questions) {
		return proto.Interaction{}, false // alike-worded questions are answered with a reply
	}
	var metaTitle, metaCwd string
	if p := n.transcriptPath(id); p != "" {
		if st, err := os.Stat(p); err == nil {
			m := n.meta(p, st)
			metaTitle, metaCwd = m.title, m.cwd
		}
	}
	cardID := outsideAskPrefix + shortHash(id+"\x00"+call.ToolUseID)
	return claude.BuildOutsideAskCard(ix, call, cardID, id, c.Cwd, c.Name, c.NameSource, metaTitle, metaCwd, time.Now()), true
}

// outsideAnswer sends the phone answer through the session inbox; the flow is in the sink, node supplies effects.
func (n *Node) outsideAnswer(ctx context.Context, session, id string, r proto.Resolution) error {
	return claude.OutsideAnswerFlow(ctx, session, id, r, n.cx.dismiss, func() *proto.Interaction {
		if c, ok := n.outsideClaude(session); ok && c.Status == "waiting" {
			if ix, ok := n.outsideAskCard(c); ok && ix.ID == id {
				return &ix
			}
		}
		return nil
	}, agentPromptLanguage, func(ctx context.Context, text string) (bool, error) {
		return n.sendOutsidePriority(ctx, session, text, nil, peerNow)
	}, n.cx.hold, func() error { return refusal(screen.PromptChanged, outsideAskGone, nil) })
}

// outsideAskGone refuses an answer to a question the session no longer waits on.
const outsideAskGone = "Claude 已经不在等这个回答了（可能在电脑上答过了，或者这一轮被中断了），这次什么都没发。"

func outsideAnswerText(ix proto.Interaction, r proto.Resolution) string {
	return claude.OutsideAnswerText(ix, r)
}

func outsideAnswerTextIn(ix proto.Interaction, r proto.Resolution, language string) string {
	return claude.OutsideAnswerTextIn(ix, r, language)
}
