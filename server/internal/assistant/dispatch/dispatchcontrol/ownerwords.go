package dispatchcontrol

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// OwnerMessageText returns the owner's own words from an item, or "" when the
// item is not theirs. The client message id is the part briefOrigin lacks:
// Persona's own notices have no source of their own and would otherwise be
// taken for the owner's words. stripContext removes Persona framing.
func OwnerMessageText(it proto.Item, stripContext func(string) string) string {
	if it.ClientMsgID == "" || it.From != "" || it.Wake {
		return ""
	}
	if prompts.ItemSource(it) != nil {
		return ""
	}
	return strings.TrimSpace(stripContext(it.Text))
}

// LatestTextInputIsTurnStarter says whether the user text item at index i is
// the input that started the current turn: the latest user text item which is
// neither queued nor a background task's notice.
func LatestTextInputIsTurnStarter(items []proto.Item, ownerIndex int) bool {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Role != "user" || it.Kind != proto.KindText || it.Queued {
			continue
		}
		if it.Task != nil && !it.Wake {
			continue // a background task's notice inside the turn, not an input that starts one
		}
		return i == ownerIndex
	}
	return false
}

// OwnerWordsAllowed reports whether the settled transcript qualifies the send
// as the owner's own words: the sent text starts with a recent owner message
// verbatim, or the latest non-queued owner input started the current turn.
func OwnerWordsAllowed(items []proto.Item, text string, ownerText func(proto.Item) string) bool {
	sent := strings.TrimSpace(text)
	var turnStarterOwner bool
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Role != "user" || it.Kind != proto.KindText {
			continue
		}
		owner := ownerText(it)
		if owner == "" {
			continue // a scheduled run, a supervision message, a relay or a system notice
		}
		if sent != "" && strings.HasPrefix(sent, owner) {
			return true // the sent text starts with the owner's own words
		}
		// The latest non-queued user input is what started the turn; an owner
		// interjection while the turn is already running (Queued) does not.
		if !it.Queued && !turnStarterOwner {
			turnStarterOwner = LatestTextInputIsTurnStarter(items, i)
		}
	}
	return turnStarterOwner
}

// NodeCall is the root Service's node call signature.
type NodeCall func(ctx context.Context, machine, method string, params, out any) error

// OwnerWordsRelay reads the source transcript through the node and decides
// whether the send is the owner's own words. An empty machine/session is a
// caller error; a read failure fails closed after logging.
func OwnerWordsRelay(ctx context.Context, machine, self, text string, call NodeCall, logf func(string, ...any), ownerText func(proto.Item) string, turns int) (bool, error) {
	if machine == "" || self == "" {
		return false, errors.New("the calling conversation is unknown")
	}
	var res struct {
		Items []proto.Item `json:"items"`
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := call(cctx, machine, assistantwire.DeviceSessionItems,
		map[string]any{"session_id": self, "turns": turns, "lazy_images": true}, &res); err != nil {
		logf("dispatch policy: read %s on %s: %v", self, machine, err)
		return false, err
	}
	return OwnerWordsAllowed(res.Items, text, ownerText), nil
}
