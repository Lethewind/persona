package screenport

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
)

// AttachDesktopVideo returns d with the hardware video channel status reports (screen_video), nil when it advertises
// none. The video channel rides the same screen session as the VNC port, so it is reported whether or not a VNC
// server greets: a client that gets as far as signing in can then offer it.
func AttachDesktopVideo(ctx context.Context, d proto.Desktop, status func(context.Context) *proto.ScreenVideo) proto.Desktop {
	d.ScreenVideo = status(ctx)
	return d
}
