package assist

import (
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// handoffCard is the feed card for a suggestion handed in from a conversation the item was handed to.
type handoffCard struct {
	Version  int                      `json:"version"`
	Kind     string                   `json:"kind"`              // reply | conclusion
	Outcome  string                   `json:"outcome,omitempty"` // a conclusion's: fyi | done
	Text     string                   `json:"text"`
	Mentions []connector.InboxMention `json:"mentions,omitempty"`
	Note     string                   `json:"note,omitempty"`
	Recap    string                   `json:"recap,omitempty"`
	Title    string                   `json:"title"`
	Source   string                   `json:"source"`
	Account  string                   `json:"account,omitempty"`
	Sender   string                   `json:"sender,omitempty"`
	Card     *proto.PendingCard       `json:"card,omitempty"` // what it asks; its buttons: the suggestion's offers
}

// HandoffCard names the feed card outside this package without adding an exported-field record.
type HandoffCard = handoffCard

// HandoffCardOf is the card for suggestion g with a conclusion's outcome; nil for one that gets none (an Agent to
// start, a handback: the item's page asks those).
func HandoffCardOf(it *record.InboxItem, g *record.InboxSuggestion, outcome string) *HandoffCard {
	switch {
	case g == nil || g.Conversation == nil || g.Handback:
		return nil
	case g.Kind == record.SuggestReply:
		outcome = ""
	case g.Kind != record.SuggestConclusion:
		return nil
	}
	return &handoffCard{Version: g.Version, Kind: g.Kind, Outcome: outcome, Text: g.Text, Mentions: slices.Clone(g.Mentions),
		Note: g.Note, Recap: it.Recap, Title: textfmt.Clip(textfmt.OneLine(it.Title), 200), Source: it.Source,
		Account: it.AccountName, Sender: it.Sender, Card: proto.WriteBackCard()}
}
