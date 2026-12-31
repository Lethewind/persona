package assist

import (
	"errors"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Sentinel outcomes the root maps to its own tool-facing error classes. Their text is not shown: the root keeps the
// existing user-facing wording for each.
var (
	ErrSuggestionStaleTurn       = errors.New("stale inbox turn")
	ErrSuggestionTodoFromHandoff = errors.New("to-do suggested from a handed-off conversation")
	ErrSuggestionFiled           = errors.New("inbox item already filed")
	ErrSuggestionReportedFiled   = errors.New("reported step on a filed inbox item")
)

// CheckSuggestionState decides whether the item still takes this hand-in for this processing turn. handed says the
// suggestion comes from a conversation the item was handed to; hidden is the ledger view's visibility answer;
// policyApplies includes both the current config and the compiled policy of this hand-in. A nil error means accepted.
func CheckSuggestionState(in SuggestIn, it *record.InboxItem, handed, hidden, policyApplies bool) error {
	review := it.ExternalReview != nil
	switch {
	case review && strings.TrimSpace(in.Item) == "":
		return errors.New("use the item and processing_turn from the Inbox review")
	case handed && !review && in.Kind == record.SuggestTodo:
		return ErrSuggestionTodoFromHandoff
	case handed && in.TaskLink != nil:
		return errors.New("task_link is only allowed in the item's own Inbox processing conversation")
	case superseded(in, it, handed):
		return ErrSuggestionStaleTurn
	case hidden:
		return record.ErrCannotReply
	case overtaken(in, it, handed, policyApplies):
		return ErrSuggestionStaleTurn
	case !handed && (in.Kind != "" || in.Follow != nil || in.TaskLink != nil) && !it.Open():
		return ErrSuggestionFiled
	}
	if err := CheckSuggestionFits(in, it, handed); err != nil {
		return err
	}
	if in.Reported != nil && !it.Open() {
		return ErrSuggestionReportedFiled
	}
	return nil
}

// CheckSuggestionFits reports whether the item takes this kind of hand-in at all: a task link needs an eligible item,
// and the agent tier admits the suggestion's kind, session and working directory.
func CheckSuggestionFits(in SuggestIn, it *record.InboxItem, handed bool) error {
	if in.TaskLink != nil && !it.TaskLinkEligible() {
		return errors.New("this inbox item is not eligible for task links")
	}
	return inboxautoagent.CheckAgentTierAdmission(it.ResponseTier, in.Kind, in.Text, in.Session, in.Cwd,
		in.Handback, handed, it.ReplyInstruction != nil || record.ChainReplyInstruction(it.Chain) != nil)
}

// SuggestionSuperseded reports whether the turn is not the item's any more.
func SuggestionSuperseded(in SuggestIn, it *record.InboxItem, handed bool) bool {
	return superseded(in, it, handed)
}

// SuggestionOvertaken reports whether the turn is not the item's any more, or new messages wait that it has not read.
func SuggestionOvertaken(in SuggestIn, it *record.InboxItem, handed, policyApplies bool) bool {
	return overtaken(in, it, handed, policyApplies)
}

// superseded reports whether the turn is not the item's any more.
func superseded(in SuggestIn, it *record.InboxItem, handed bool) bool {
	return !handed && (it.Agent == nil || in.ProcessingTurn != it.Agent.ProcessingTurn)
}

// overtaken reports whether the turn is not the item's any more, or new messages wait that it has not read.
func overtaken(in SuggestIn, it *record.InboxItem, handed, policyApplies bool) bool {
	return superseded(in, it, handed) || !handed && inboxreconcile.ShouldRejectSuggestForPendingNewMessages(
		in.Kind, in.Outcome, policyApplies,
		slices.ContainsFunc(it.Agent.Pending, func(n record.InboxNote) bool { return n.Name == prompts.NoteNewMessages }))
}
