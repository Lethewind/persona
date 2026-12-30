package channelpace_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type endedHost struct {
	channelpace.HandlerHost
	channel, away string
	calls         int
}

func (*endedHost) BackgroundLang() i18n.Lang { return i18n.En }
func (*endedHost) BoardChanged()             {}
func (*endedHost) ResolutionHow(_ i18n.Lang, ix proto.Interaction, _ proto.Resolution) string {
	return "how " + ix.ID + " ended"
}
func (h *endedHost) EndedChannel(ix proto.Interaction, how string, _, away bool) {
	h.calls++
	if away {
		h.away = ix.ID
	} else {
		h.channel = how
	}
}

func TestEndedChannelGetsTheResult(t *testing.T) {
	yes, ix := true, proto.Interaction{ID: "ix_1"}
	for name, c := range map[string]struct {
		r             *proto.Resolution
		channel, away string
	}{
		"answered":   {&proto.Resolution{Allow: &yes}, "how ix_1 ended", ""},
		"withdrawn":  {nil, channelpace.EndedHow(i18n.En, ix, nil, nil), ""},
		"unreadable": {&proto.Resolution{Dismiss: true, Reason: proto.DismissedUnreadable}, "", "ix_1"},
	} {
		h := &endedHost{}
		channelpace.EndedDispatch(h, ix, c.r)
		if h.channel != c.channel || h.away != c.away || h.calls != 1 {
			t.Errorf("%s: channel %q, away %q, calls %d; want %q, %q", name, h.channel, h.away, h.calls, c.channel, c.away)
		}
	}
}
