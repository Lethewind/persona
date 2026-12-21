package bus

import (
	"context"
	"errors"
	"io"
	"iter"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// FilterCapabilityNames bounds distinct nonempty names (<=64B) to limit and returns overflow names.
func FilterCapabilityNames(in []string, limit int) (out, cut []string) {
	for _, c := range in {
		if c = strings.TrimSpace(c); c == "" || len(c) > 64 || slices.Contains(out, c) || slices.Contains(cut, c) {
			continue
		}
		if len(out) < limit {
			out = append(out, c)
		} else {
			cut = append(cut, c)
		}
	}
	return out, cut
}

// SameNameSet compares distinct names regardless of order.
func SameNameSet(a, b []string) bool {
	if slices.Equal(a, b) {
		return true
	}
	return len(a) == len(b) && !slices.ContainsFunc(a, func(name string) bool { return !slices.Contains(b, name) })
}

// BodyRefusalCode returns the RPC code when a manager refused a streamed HTTP body for inline retry.
func BodyRefusalCode(err error) string {
	var coded *rpc.Error
	if errors.As(err, &coded) && (coded.Code == assistantwire.CodeBodyIncomplete || coded.Code == CodeUnknownMethod) {
		return coded.Code
	}
	return ""
}

// OnCancel registers interrupt on ctx cancellation and returns a cleanup that joins any active run.
func OnCancel(ctx context.Context, interrupt func()) func() {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { defer close(done); interrupt() })
	return func() {
		if !stop() {
			<-done
		}
	}
}

// WriteBodyChunks streams binary chunks onto c and closes normally after the last chunk.
func WriteBodyChunks(ctx context.Context, c *websocket.Conn, chunks iter.Seq[[]byte]) bool {
	defer c.CloseNow()
	ctx = c.CloseRead(ctx)
	for b := range chunks {
		if c.Write(ctx, websocket.MessageBinary, b) != nil {
			return false
		}
	}
	_ = c.Close(websocket.StatusNormalClosure, "")
	return true
}

// RetainSpool writes b to file while no memory suffix exists, falling back to memory on write error.
func RetainSpool(file *os.File, prefix *int64, memory *[]byte, b []byte) {
	if file != nil && *memory == nil {
		n, err := file.Write(b)
		*prefix += int64(n)
		if err == nil {
			return
		}
		b = b[n:]
	}
	*memory = append(*memory, b...)
}

// PumpRelayUpload copies an upload stream onto c as binary frames until exact-size EOF.
func PumpRelayUpload(ctx context.Context, c *websocket.Conn, body io.Reader, size int64, timer *time.Timer, budget time.Duration, chunk []byte, readBlock func(io.Reader, []byte) (int, error), onReading func(bool), onChunk func([]byte)) (consumed int64, completed bool, readErr error) {
	for ctx.Err() == nil {
		onReading(true)
		if ctx.Err() != nil {
			onReading(false)
			return consumed, false, nil
		}
		n, err := readBlock(body, chunk)
		onReading(false)
		if n > 0 {
			consumed += int64(n)
			if onChunk != nil {
				onChunk(chunk[:n])
			}
		}
		if err != nil && err != io.EOF {
			if ctx.Err() == nil {
				return consumed, false, err
			}
			return consumed, false, nil
		}
		if consumed > size {
			return consumed, false, nil
		}
		if n > 0 {
			timer.Reset(budget)
			if werr := c.Write(ctx, websocket.MessageBinary, chunk[:n]); !timer.Stop() || werr != nil {
				return consumed, false, nil
			}
		}
		if err == io.EOF {
			if consumed == size {
				timer.Reset(budget)
				_ = c.Close(websocket.StatusNormalClosure, "")
				return consumed, true, nil
			}
			return consumed, false, nil
		}
	}
	return consumed, false, nil
}

// IsLoopbackHub reports whether hub's URL resolves to this machine's loopback address.
func IsLoopbackHub(hub string) bool {
	u, err := url.Parse(hub)
	if err != nil {
		return false
	}
	if u.Hostname() == "localhost" {
		return true
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && ip.IsLoopback()
}
