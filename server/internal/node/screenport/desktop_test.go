package screenport

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// desktop.status carries the hardware video channel the screen-share module advertises (screen_video), whether or
// not a VNC server greets: it rides the same screen session as the VNC port.
func TestAttachDesktopVideo(t *testing.T) {
	video := &proto.ScreenVideo{Version: 1, Codecs: []string{"h264"}, Permission: "granted"}
	d := AttachDesktopVideo(context.Background(), proto.Desktop{VNC: true, Port: 5900}, func(context.Context) *proto.ScreenVideo {
		return video
	})
	if d.ScreenVideo != video || !d.VNC || d.Port != 5900 {
		t.Fatalf("desktop.status keeps the handshake and adds the channel: %+v", d)
	}

	none := AttachDesktopVideo(context.Background(), proto.Desktop{}, func(context.Context) *proto.ScreenVideo { return nil })
	if none.ScreenVideo != nil {
		t.Fatalf("a node without a helper reports none: %+v", none.ScreenVideo)
	}
}
