package node

// A Linux or Windows computer's own desktop over VNC (docs/extensions/computer-use.md "Linux and Windows desktops"):
// desktop.status says whether an RFB server answers on the loopback, on which port (PERSONA_DESKTOP_VNC_PORT, else
// 5900-5909), what it offers before any sign-in, and which hardware video channel this node advertises. The node reads
// the handshake only: it never signs in, keeps nothing and opens no listener; the app's VNC reaches the server over
// the hub's authorized port relay (port.dial), as for a Mac's Screen Sharing.

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/screenport"
	"github.com/nwverse/persona/server/internal/proto"
)

func init() {
	nodeRPC("desktop.status", func(_ *Node, ctx context.Context, _ json.RawMessage) (proto.Desktop, error) {
		return desktopStatus(ctx), nil
	})
}

// desktopPortEnv names the port this computer's VNC server listens on (1-65535), for a server set up away from the
// defaults: with it the node looks only there. Without it the node looks at 5900, then at 5901-5909 (displays :1 to
// :9, where TigerVNC's vncserver and similar put a desktop by default) and reports the first that greets.
const desktopPortEnv = "PERSONA_DESKTOP_VNC_PORT"

// defaultDesktopPort is where a VNC server listens by default (display :0), the same port as a Mac's Screen Sharing.
const defaultDesktopPort = screenPort

// desktopPorts are the loopback ports desktop.status looks at, in order: the configured one alone, or the defaults.
func desktopPorts(getenv func(string) string) []int {
	if v := strings.TrimSpace(getenv(desktopPortEnv)); v != "" {
		if p, err := strconv.Atoi(v); err == nil && p > 0 && p <= 65535 {
			return []int{p}
		}
	}
	out := []int{defaultDesktopPort}
	for display := 1; display <= 9; display++ {
		out = append(out, defaultDesktopPort+display)
	}
	return out
}

// desktopStatus is desktop.status: the RFB server that greets on this computer's loopback, its port, and the video channel.
func desktopStatus(ctx context.Context) proto.Desktop {
	return screenport.AttachDesktopVideo(ctx, probeDesktop(ctx, desktopPorts(os.Getenv), func(port int) string {
		return net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	}), screenVideoStatus)
}

// probeDesktop is desktopStatus with the ports and their addresses given (the tests' own listeners).
func probeDesktop(ctx context.Context, ports []int, addr func(int) string) proto.Desktop {
	d := proto.Desktop{}
	for _, port := range ports {
		if d = readRFBHandshake(ctx, addr(port)); d.VNC {
			d.Port = port
			break
		}
	}
	d.Checked = time.Now()
	return d
}

// maxSecurityTypes bounds what is read of a server's offer (RFB allows 255; real ones send a handful).
const maxSecurityTypes = 32

// readRFBHandshake reads addr's RFB greeting and, for 3.7 and later, the security types it offers; a 3.3 server
// names its one type itself. It answers the greeting with the same version family the app's client speaks, then
// closes before choosing a type: nothing is signed in to, and no credential is sent.
func readRFBHandshake(ctx context.Context, addr string) proto.Desktop {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var dialer net.Dialer
	c, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return proto.Desktop{}
	}
	defer c.Close()
	deadline, _ := ctx.Deadline()
	_ = c.SetDeadline(deadline)
	greeting := make([]byte, 12)
	if _, err := io.ReadFull(c, greeting); err != nil || string(greeting[:4]) != "RFB " {
		return proto.Desktop{}
	}
	d := proto.Desktop{VNC: true, Version: strings.TrimRight(string(greeting), "\n")}
	minor, _ := strconv.Atoi(string(greeting[8:11]))
	if string(greeting[4:7]) == "003" && minor < 7 {
		// RFB 3.3: the server picks the type and sends it as a u32 after the client's version.
		if _, err := c.Write([]byte("RFB 003.003\n")); err != nil {
			return d
		}
		var t [4]byte
		if _, err := io.ReadFull(c, t[:]); err == nil {
			if n := int(t[0])<<24 | int(t[1])<<16 | int(t[2])<<8 | int(t[3]); n > 0 && n < 256 {
				d.SecurityTypes = []int{n}
			}
		}
		return d
	}
	if _, err := c.Write([]byte("RFB 003.008\n")); err != nil {
		return d
	}
	var n [1]byte
	if _, err := io.ReadFull(c, n[:]); err != nil || n[0] == 0 {
		return d // 0: it refuses this client, with a reason that is not read
	}
	types := make([]byte, min(int(n[0]), maxSecurityTypes))
	if _, err := io.ReadFull(c, types); err != nil {
		return d
	}
	for _, t := range types {
		d.SecurityTypes = append(d.SecurityTypes, int(t))
	}
	return d
}
