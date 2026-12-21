package node

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// An error Antigravity shows only on its screen (#26936): quota/turn errors omitted from transcript.jsonl are
// read once off the pane and merged into the conversation's history and turn evidence.
const (
	agyScreenErrorSettle = 5 * time.Second
	agyScreenErrorGap    = 32
	agyScreenErrorRows   = 40
	agyScreenErrorFew    = 15
	agyScreenErrorWrap   = 3
	agyScreenErrorTries  = 3
	agyScreenErrorsKept  = 8
	agyScreenErrorConvs  = 256
)

var agyScreenErrorReadFn = func(n *Node, ctx context.Context, pane string, rows int) (string, error) {
	return n.readPane(ctx, pane, "recent-unwrapped", rows)
}

func parseAgyScreenError(text, conversation string, inputSeq int) (index int, message string, ok bool) {
	return panebind.ParseAgyScreenErrorPlain(screen.Plain(strings.ReplaceAll(text, "\r\n", "\n")), conversation, inputSeq, agyScreenErrorGap, agyScreenErrorWrap)
}

func agyScreenErrorStep(conversation string, index int, message string, inputAt time.Time) agyStep {
	return transcriptindex.AgyScreenErrorStep(conversation, index, message, inputAt)
}

func (n *Node) agyReadScreenError(id, pane, conversation, status string, turn agyTurnEvidence, complete bool, now time.Time) bool {
	return n.agyScreenErrorOf(pane, conversation, status, turn, complete, now, func() bool {
		return n.agyConversation(id, pane) == conversation
	})
}

func (n *Node) agyScreenErrorOf(pane, conversation, status string, turn agyTurnEvidence, complete bool, now time.Time, bound func() bool) bool {
	if !n.agyScreenErrorDue(pane, conversation, status, turn, complete, now) || !bound() {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	text, err := agyScreenErrorReadFn(n, ctx, pane, agyScreenErrorRows)
	if errors.Is(err, herdr.ErrTruncated) {
		text, err = agyScreenErrorReadFn(n, ctx, pane, agyScreenErrorFew)
	}
	if err == nil && !bound() {
		return false
	}
	var step agyStep
	found := false
	if err == nil {
		if index, message, ok := parseAgyScreenError(text, conversation, turn.InputSeq()); ok {
			step, found = agyScreenErrorStep(conversation, index, message, turn.InputAt()), true
		}
	}
	return n.agyScreenErrs.Record(conversation, turn.InputSeq(), err != nil, found, step, agyScreenErrorTries, agyScreenErrorsKept, agyScreenErrorConvs)
}

func (n *Node) agyScreenErrorDue(pane, conversation, status string, turn agyTurnEvidence, complete bool, now time.Time) bool {
	if pane == "" || !complete || status != proto.StatusIdle && status != proto.StatusDone || !uuidRe.MatchString(conversation) ||
		turn.InputSeq() == 0 || turn.LastSeq() != turn.InputSeq() || turn.TurnError() != "" || turn.InputAt().IsZero() ||
		now.Sub(turn.InputAt()) < agyScreenErrorSettle {
		return false
	}
	return n.agyScreenErrs.Due(conversation, turn.InputSeq(), agyScreenErrorGap)
}

func (n *Node) agyScreenErrorSteps(conversation string) ([]agyStep, int) {
	return n.agyScreenErrs.Steps(conversation)
}

func (n *Node) agyTurnScreenError(conversation string, turn agyTurnEvidence) (agyTurnEvidence, int64) {
	errs, version := n.agyScreenErrorSteps(conversation)
	for _, e := range errs {
		turn = turn.WithScreenError(e)
	}
	return turn, int64(version)
}
