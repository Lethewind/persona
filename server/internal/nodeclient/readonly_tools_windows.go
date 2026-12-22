//go:build windows

package nodeclient

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
)

// The first sandbox command can create cap_sid after node startup. Give the
// node's bounded ACL refresh time to admit this same socket and capability.
func retryReadonlyToolDial(ctx context.Context, path string, req any, original error) (net.Conn, error) {
	if !errors.Is(original, windows.WSAEACCES) && !os.IsPermission(original) || filepath.Base(path) != "node.sock" || !ReadonlyToolRetryableRequest(req) {
		return nil, original
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, original
		case <-tick.C:
		}
		var d net.Dialer
		c, err := d.DialContext(ctx, "unix", path)
		if err == nil {
			return c, nil
		}
		if !errors.Is(err, windows.WSAEACCES) && !os.IsPermission(err) {
			return nil, err
		}
	}
}
