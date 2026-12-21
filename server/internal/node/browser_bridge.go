package node

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/machineops/displays"
	"github.com/nwverse/persona/server/internal/node/computerport"
	"github.com/nwverse/persona/server/internal/proto"
)

// browserBridgeFor returns the active computer-use module's ego bridge. It is a package variable so tests can replace
// it with a fake, exactly as iphoneBridgeFor does.
var browserBridgeFor = computerport.Browser

// errBrowserUnavailable is returned for an ego call when the computer-use module supplied no bridge: a build with
// persona_without_computer_use/persona_core_only, or one the hub switched off. builtinProgramsInfo already hides ego
// in that case, so this is the defensive answer for a direct or N-1-named call.
var errBrowserUnavailable = errors.New("ego browser is unavailable on this node: the computer-use module is not built in or is switched off")

// enrichBrowserStatus adds the machine-wide peripheral fields to the ego status the module returns. The screen and
// phone probes are shared with the Cua/computer status and stay in the node core, so the module's own Status carries
// only ego state plus its job; this is the one place the full browser.status answer is assembled. Checked is stamped
// last, after the probes, as it was when browserStatus lived in the root.
func enrichBrowserStatus(ctx context.Context, b proto.Browser) proto.Browser {
	b.ScreenSharing = screenSharing(ctx)
	b.Displays = displays.ScreenDisplays(ctx, b.ScreenSharing)
	b.ScreenVideo = screenVideoStatus(ctx) // #3954: nil until advertiseScreenVideo
	b.ScreenInput = screenInputStatus(ctx) // #7775: nil without Persona Input
	b.PhoneScreen = phoneScreenStatus(ctx) // #9314: nil without a Persona Input that has it
	b.Checked = time.Now().UTC()           // last: the hub keeps the answer with the latest (keepBrowser)
	return b
}
