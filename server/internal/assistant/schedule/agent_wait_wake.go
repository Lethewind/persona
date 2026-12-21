package schedule

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ErrWakeRefused marks a wake the runtime refused for a cause the same request cannot get past: a bare 400 or
// INVALID_ARGUMENT, an input context overflow, an image the API rejects, or an account that needs a sign-in. Replaying
// it changes nothing, so its caller stops instead of retrying (#32334).
var ErrWakeRefused = errors.New("the agent refused the wake for a reason the same request cannot get past")

const (
	// wakeSendWait bounds an ordinary wake send.
	wakeSendWait = 90 * time.Second
	// wakeCompactWait covers the compaction a nearly full conversation needs before the message goes in, as
	// agent_send's compactSendWait does: the runtime's own /compact takes minutes.
	wakeCompactWait = 15 * time.Minute
)

// SendAgentWaitWake uses the existing node message ID and confirms queued attempts from their transcript receipt.
// A nearly full conversation is compacted by its own runtime first, as agent_send asks (#11137, #32334).
func SendAgentWaitWake(ctx context.Context, host platform.Base, target proto.Session, id, text string, retry bool) error {
	wait := wakeSendWait
	params := map[string]any{"session_id": target.SessionID, "text": text, "client_msg_id": id}
	if proto.ContextNearlyFull(int(target.ContextTokens), int(target.ContextWindow)) {
		// A runtime Persona can compact compacts before this text goes in; one it cannot sends it as before, and a
		// refusal that names an overflow is classified below instead of replayed.
		params["compact_if_full"] = true
		wait = wakeCompactWait
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wait)
	defer cancel()
	if retry {
		var history struct{ Items []proto.Item }
		if err := host.Call(ctx, target.MachineID, "session.items", map[string]any{"session_id": target.SessionID, "turns": 3, "lazy_images": true}, &history); err != nil {
			return err
		}
		queued := false
		for _, item := range history.Items {
			if item.Role == "user" && item.ClientMsgID == id {
				if !item.Queued {
					return nil
				}
				queued = true
			}
		}
		if queued {
			return errors.New("wake is queued; delivery is not confirmed yet")
		}
	}
	var receipt struct {
		OK               bool `json:"ok"`
		Queued           bool `json:"queued"`
		CompactAfterTurn bool `json:"compact_after_turn"`
		WaitsOnComputer  bool `json:"waits_on_computer"`
	}
	if err := host.Call(ctx, target.MachineID, "session.send", params, &receipt); err != nil {
		if wakeRefusalPermanent(err) {
			return fmt.Errorf("%w: %w", ErrWakeRefused, err)
		}
		return err
	}
	if !receipt.OK || receipt.Queued || receipt.CompactAfterTurn || receipt.WaitsOnComputer {
		return errors.New("node did not confirm wake delivery")
	}
	return nil
}

// wakeRefusalPermanent reports whether a wake send's error names a permanent cause. It reads the same signals as the
// scheduled retry classifier (ClassifyTransientErrorText) so the two paths cannot drift; an unclassified error is not
// permanent, and keeps its existing retry.
func wakeRefusalPermanent(err error) bool {
	if err == nil {
		return false
	}
	text := err.Error()
	if proto.UnrecoverableTurnErrorCode(text) != "" ||
		assistantwire.InlineMediaBudgetErrorText(text) ||
		assistantwire.ImageLimitErrorText(text) ||
		assistantwire.ContextTooLongErrorText(text) ||
		assistantwire.ToolSearchRefused(text) {
		return true
	}
	return scheduledrun.HasPermanentTransientMarker(text)
}
