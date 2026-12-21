package termhost

import (
	"context"
	"io"
	"net"
	"time"
)

// AnswersRFB reports whether what listens at addr greets with RFB's version
// ("RFB 003.889" from macOS Screen Sharing). It is a pure local TCP probe with
// a bounded dial/read deadline; the node keeps the localhost:5900 binding and
// the macOS Surface wiring.
func AnswersRFB(ctx context.Context, addr string) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	greeting := make([]byte, 4)
	_, err = io.ReadFull(c, greeting)
	return err == nil && string(greeting) == "RFB "
}
