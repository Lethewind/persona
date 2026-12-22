//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/proto"
)

// The agents' cards are the lark module's (its asks.go and ask_cards.go, #13404). The tests here stay black-box
// tests of the assistant: they drive the interaction port (larkhost.Asks) with the real core behind it, so what a
// card says of the core (who asks, the task, the conversation's page) and where it goes are checked end to end. They
// keep the names the code had in the core; each needs the module (needsLarkLayer).

// The cards' limits the tests name (the lark module's ask_cards.go).
const (
	maxFormQuestions = 6    // more questions than this are answered in the app
	maxPlanRunes     = 5000 // runes of a plan shown on its card
)

// answeredCard is ix's card once it is over.
func (s *Service) answeredCard(ctx context.Context, ix proto.Interaction, how string) *botcard.Card {
	return s.larkModule().(askCards).AnsweredCard(ctx, ix, how)
}

// feishuInteractionDone: a card is over.
func (s *Service) feishuInteractionDone(ix proto.Interaction, how string) {
	s.larkModule().AskEnded(ix, how, false)
}

// postInteractionCard posts ix's card whatever the switches say.
func (s *Service) postInteractionCard(ctx context.Context, ix proto.Interaction) {
	_ = s.larkModule().AskPost(ctx, ix)
}

// feishuDetach: the cards ids are about to end because their node went away.
func (s *Service) feishuDetach(ids []string) { s.larkModule().AskDetached(ids, resumeGrace) }
