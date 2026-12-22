package channelpace

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

// LastTurnPort reads one conversation's recent items and decides whether the
// mirror must skip the turn because the watched bus already observed it.
type LastTurnPort interface {
	Items(ctx context.Context, machine, session string) ([]proto.Item, error)
	WatchedMirror(ctx context.Context, items []proto.Item, machine, session string) bool
}

// LastTurnOf returns the conversation's last asked text, its assembled answer
// and a stable turn identity (the last item id, else its timestamp). ok is
// false when there is no answer or the watched mirror already covered the
// turn. It is the moved body of the root channelLastTurnOf.
func LastTurnOf(ctx context.Context, p LastTurnPort, machine, session string) (asked, answer, turn string, ok bool) {
	return LastTurnMatching(ctx, p, machine, session, nil)
}

// LastTurnMatching checks eligibility on the same transcript used to assemble the answer.
func LastTurnMatching(ctx context.Context, p LastTurnPort, machine, session string, accept func([]proto.Item) bool) (asked, answer, turn string, ok bool) {
	items, err := p.Items(ctx, machine, session)
	if err != nil || accept != nil && !accept(items) {
		return "", "", "", false
	}
	if p.WatchedMirror(ctx, items, machine, session) {
		return "", "", "", false
	}
	for _, it := range items {
		if it.Role == "user" && it.Kind == proto.KindText && asked == "" {
			asked = strings.TrimSpace(it.Text)
		}
	}
	var texts []string
	for _, part := range channel.Answer(items) {
		texts = append(texts, part.Text)
	}
	answer = strings.TrimSpace(strings.Join(texts, "\n\n"))
	if n := len(items); n > 0 {
		if turn = items[n-1].ID; turn == "" {
			turn = items[n-1].TS.UTC().Format(time.RFC3339Nano)
		}
	}
	return asked, answer, turn, answer != ""
}
