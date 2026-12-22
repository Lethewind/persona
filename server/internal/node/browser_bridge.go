package node

import (
	"context"
	"errors"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/machineops/displays"
	"github.com/nwverse/persona/server/internal/node/computerport"
	"github.com/nwverse/persona/server/internal/proto"
)

// browserBridgeFor returns the active computer-use module's ego bridge (overridden in tests).
var browserBridgeFor = computerport.Browser

var errBrowserUnavailable = errors.New("ego browser is unavailable on this node: the computer-use module is not built in or is switched off")

// enrichBrowserStatus adds macOS peripheral fields and stamps Checked when browser status is active.
func enrichBrowserStatus(ctx context.Context, b proto.Browser) proto.Browser {
	if runtime.GOOS == "darwin" {
		b.ScreenSharing = screenSharing(ctx)
		b.Displays = displays.ScreenDisplays(ctx, b.ScreenSharing)
		b.ScreenVideo = screenVideoStatus(ctx)
		b.ScreenInput = screenInputStatus(ctx)
		b.PhoneScreen = phoneScreenStatus(ctx)
	}
	if runtime.GOOS == "darwin" || b.Backend != "" || b.Installed || b.SetUp || b.Ready || b.Enabled || b.Note != "" || b.Job != nil {
		b.Checked = time.Now().UTC()
	}
	return b
}
