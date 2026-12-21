package node

import (
	"context"
	"encoding/base64"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/host"
)

// newTestStream builds a stream for white-box node tests after the stream core moved to termhost.
func newTestStream(cancel context.CancelFunc, output *localTermWatch) *termStream {
	return termhost.NewStream(cancel, output)
}

// newTestSize builds a pane grid size for tests.
func newTestSize(cols, rows int) termSize { return termhost.NewSize(cols, rows) }

// gateFrame builds a base64-encoded terminal frame for gate/output tests.
func gateFrame(data string, full bool) host.Frame {
	return host.Frame{Data: base64.StdEncoding.EncodeToString([]byte(data)), Full: full, Width: 40, Height: 2}
}

// gateBytes decodes the base64 payloads of frames in order into the merged terminal bytes.
func gateBytes(t *testing.T, frames []host.Frame) []byte {
	t.Helper()
	var joined []byte
	for _, frame := range frames {
		var err error
		joined, err = base64.StdEncoding.AppendDecode(joined, []byte(frame.Data))
		if err != nil {
			t.Fatal(err)
		}
	}
	return joined
}

// newTerminalEmitter exposes the moved per-epoch frame emitter to node output tests.
func newTerminalEmitter(n *Node, id string, s *termStream) *termhost.FrameEmitter {
	return n.termManager().NewEmitter(id, s)
}
