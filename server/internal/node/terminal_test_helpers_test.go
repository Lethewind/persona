package node

import (
	"context"
	"encoding/base64"
	"errors"
	"sync"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
)

type fakeTermControl struct {
	done    chan struct{}
	once    sync.Once
	onClose func()
}

func (c *fakeTermControl) Input(string) error               { return nil }
func (c *fakeTermControl) Resize(int, int) error            { return nil }
func (c *fakeTermControl) Scroll(int, bool, int, int) error { return nil }
func (c *fakeTermControl) Click(int, int) error             { return nil }
func (c *fakeTermControl) Done() <-chan struct{}            { return c.done }
func (c *fakeTermControl) Err() error                       { return errors.New("closed") }
func (c *fakeTermControl) Close() {
	c.once.Do(func() {
		if c.onClose != nil {
			c.onClose()
		}
		close(c.done)
	})
}

// newTestStream builds a stream for white-box node tests after the stream core moved to termhost.
func newTestStream(cancel context.CancelFunc, output *termhost.OutputWatch) *termStream {
	return termhost.NewStream(cancel, output)
}

// gateFrame builds a base64-encoded terminal frame for gate/output tests.
func gateFrame(data string, full bool) host.Frame {
	return host.Frame{Data: base64.StdEncoding.EncodeToString([]byte(data)), Full: full, Width: 40, Height: 2}
}
