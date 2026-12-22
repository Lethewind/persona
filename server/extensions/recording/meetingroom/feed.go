package meetingroom

import (
	"github.com/nwverse/persona/server/extensions/recording/livealgo"
)

// FeedBatchInput is the projection of the meeting live log and asks the feed
// batch rule reads. Segments are the live sentences, asks the stored asks,
// fed the last feed position and fresh/end flags from the feed book.
type feedBatchInput struct {
	Segments []livealgo.Segment
	Asks     []*liveAsk
	Fed      int
	Fresh    bool
	End      bool
}

// FeedBatchInput is the exported alias.
type FeedBatchInput = feedBatchInput

// FeedBatch is the pure batch result the room feed sends.
type feedBatch struct {
	Upto    int
	Lines   []livealgo.Segment
	LeftOut int
	Answers []livealgo.FeedAsk
	Asks    map[livealgo.AskID]bool
	SoFar   bool
	End     bool
}

// FeedBatch is the exported alias.
type FeedBatch = feedBatch

// BuildFeedBatch adapts the package ask records onto livealgo.FeedAsk and
// applies the verbatim FeedBatchOf selection (12000-rune latest lines,
// answered-and-unfed asks, fresh/end semantics).
func BuildFeedBatch(in FeedBatchInput) FeedBatch {
	asks := make([]livealgo.FeedAsk, 0, len(in.Asks))
	for _, a := range in.Asks {
		state := livealgo.AskState("")
		switch a.State {
		case AskAnswered:
			state = livealgo.AskAnswered
		}
		asks = append(asks, livealgo.FeedAsk{
			ID:     livealgo.AskID(a.ID),
			State:  state,
			Answer: a.Answer,
			Fed:    a.Fed,
		})
	}
	b := livealgo.FeedBatchOf(in.Segments, asks, in.Fed, in.Fresh, in.End)
	out := FeedBatch{
		Upto:    b.Upto,
		Lines:   b.Lines,
		LeftOut: b.LeftOut,
		Answers: b.Answers,
		Asks:    b.Asks,
		SoFar:   b.SoFar,
		End:     b.End,
	}
	return out
}

// BatchAskIDs returns the ask ids a feed batch marks as fed, in log order.
func BatchAskIDs(b FeedBatch) []string {
	out := make([]string, 0, len(b.Asks))
	for _, a := range b.Answers {
		if b.Asks[a.ID] {
			out = append(out, string(a.ID))
		}
	}
	return out
}
