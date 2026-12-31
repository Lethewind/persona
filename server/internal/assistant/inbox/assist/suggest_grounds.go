package assist

import (
	"reflect"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// SuggestGrounds is what the judgements of a hand-in went by that are made once, before it is taken: a model, or a
// gate whose answer the text was judged with. An item that moves is looked at again, but these are not made again:
// when one of them would be about something else now, the hand-in is not taken. Its fields stay private to this package.
type SuggestGrounds struct {
	ruled policyGrounds
	asked askedGrounds // counts only under a reply policy
	read  readGrounds
}

type policyGrounds struct {
	applies  bool
	policy   *assistantwire.InboxReplyPolicyConfig
	review   bool // the text is still to be judged with the user's instruction
	category [4]string
	reviewed bool
	decision *record.InboxReplyPolicySnapshot // without the time it was made: the same decision made again is no other one
}

type askedGrounds struct {
	version     string                  // of the item's text
	instruction *record.InboxChainEntry // the user's, not answered yet
}

type readGrounds struct {
	options    []assistantwire.DocRow // what the changes of a document's status were chosen from
	seq        int                    // of the suggestion the composer wrote after, with what it read
	last, text string
}

// NewSuggestGrounds captures the policy, unanswered instruction and document-read facts for one hand-in.
func NewSuggestGrounds(it *record.InboxItem, kind, text string, cfg assistantwire.InboxConfig, policy record.ReplyPolicySpec,
	hasChanges, written bool) (g SuggestGrounds) {
	rules := cfg.ReplyPolicy
	if kind == record.SuggestReply || kind == record.SuggestAgent {
		instruction, review := record.ReplyInstructionForSuggestion(it, text, rules)
		g.asked = askedGrounds{record.ReplyPolicyContentVersion(it), instruction}
		if record.ReplyPolicyApplies(rules, it) || policy.AppliesTo(it) {
			g.ruled = policyGrounds{true, rules, review, [4]string{it.ReplyCategory, it.ReplyMode, it.ReplyClassifiedOf, it.ReplyPolicyRev},
				it.ReplyReviewed, record.CloneReplyPolicySnapshot(it.ReplyPolicy)}
			if g.ruled.decision != nil {
				g.ruled.decision.At = time.Time{}
			}
		}
	}
	if hasChanges && it.Doc != nil {
		g.read.options = it.Doc.Rows
	}
	if written {
		g.read.seq, g.read.last, g.read.text = it.SuggestSeq, it.Last, it.Context
	}
	return g
}

// Moved reports why a hand-in judged by g is not taken when now is what it would be judged by. The conversation has to
// look at an item that says or asks something else; when only the policy moved, its answer still is one to what it read.
func (g SuggestGrounds) Moved(now SuggestGrounds) (staleTurn, policyMoved bool) {
	switch {
	case !reflect.DeepEqual(g.read, now.read), g.ruled.applies && !reflect.DeepEqual(g.asked, now.asked):
		return true, false
	case !reflect.DeepEqual(g.ruled, now.ruled):
		return false, true
	}
	return false, false
}

// OwnerReplyInstruction describes the owner's unanswered instruction and where the hand-in came from, for the reply
// grounding check. An empty origin fields mean the item's processing conversation.
func OwnerReplyInstruction(it *record.InboxItem, from *assistantwire.SessionRef) string {
	instr, fm, fs := "", "", ""
	if it.ReplyInstruction != nil {
		instr = it.ReplyInstruction.Detail
	}
	if from != nil {
		fm, fs = from.MachineID, from.SessionID
	}
	return inboxreconcile.OwnerReplyInstruction(it.Chain, instr, fm, fs, func(e record.InboxChainEntry) (string, string, string, string, string, string) {
		if e.Link != nil {
			return e.Kind, e.Via, e.Detail, e.Link.Type, e.Link.MachineID, e.Link.SessionID
		}
		return e.Kind, e.Via, e.Detail, "", "", ""
	})
}
