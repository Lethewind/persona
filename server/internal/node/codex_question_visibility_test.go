//go:build !node_shard || node_codex

package node

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestNativeCodexQuestionDirectoryChanges(t *testing.T) {
	for _, route := range []string{"pane", "desktop"} {
		t.Run(route, func(t *testing.T) {
			var n *Node
			var id, rollout string
			if route == "pane" {
				n, _, rollout = codexNode(t, proto.StatusIdle, cxAsyncCall)
				id = cxID
			} else {
				n, id, _, rollout = appEffortChat(t)
				appendLine(t, rollout, cxToday(cxAsyncItemLine))
			}
			// One open index and one completed call exercise both sides of a native snapshot.
			appendLine(t, rollout, cxToday(strings.ReplaceAll(cxAsyncItemLine, "call_a1", "call_closed")))
			reply := transcript.CodexReplyMessage([]transcript.CodexReply{{QuestionItemID: transcript.QuestionItemID("call_closed", 0), Answer: "Green"}})
			appendLine(t, rollout, cxUserLine(reply))
			listed := func() bool {
				return slices.ContainsFunc(n.sessionList(t.Context(), false), func(s proto.Session) bool { return s.SessionID == id })
			}
			if !listed() {
				t.Fatal("expected the initial session in the list")
			}
			cards := n.codexCardsNow(t.Context(), id)
			if len(cards) != 1 || len(n.nativeQuestionFacts(t.Context())) != 1 {
				t.Fatal("expected an open native card and a separate receipt")
			}
			first := cards[0].ix
			if first.Cwd == "" {
				t.Fatal("missing session directory")
			}
			if n.cdirs == nil {
				n.cdirs = newClaudeDirs()
			}
			n.setBlockedClaudeDirs([]string{first.Cwd})
			// Card and session inventories tick independently. The previous card source may
			// still be cached when this directory becomes ineligible.
			n.syncCodexCards(t.Context())
			if n.cx.sent != "" {
				t.Errorf("hidden directory still published a card: %s", n.cx.sent)
			}
			if facts := n.nativeQuestionFacts(t.Context()); len(facts) != 0 {
				t.Errorf("hidden directory still reported %d native receipts", len(facts))
			}
			if got := n.codexCardsNow(t.Context(), id); len(got) != 0 {
				t.Errorf("hidden directory still available through original card lookup")
			}
			res := proto.Resolution{Answers: map[string]string{first.Questions[0].Question: "Green"}}
			if code := refusalCode(n.codexAnswerAtDelivery(t.Context(), id, first.ID, first.CreatedAt, res, true, true)); code != proto.CodexAnswerGone {
				t.Errorf("saved card in a blocked directory returned %q", code)
			}
			if listed() {
				t.Fatal("directory was not filtered from the session list")
			}
			n.setBlockedClaudeDirs(nil)
			if !listed() {
				t.Fatal("restored session missing from list")
			}
			cards = n.codexCardsNow(t.Context(), id)
			if len(cards) != 1 || cards[0].ix.ID != first.ID || !cards[0].ix.CreatedAt.Equal(first.CreatedAt) || len(n.nativeQuestionFacts(t.Context())) != 1 {
				t.Fatal("unblocking lost the original question or receipt")
			}
		})
	}
}
