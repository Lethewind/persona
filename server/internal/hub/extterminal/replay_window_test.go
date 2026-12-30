package extterminal_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/hub/extterminal"
	"github.com/nwverse/persona/server/internal/hub/extterminal/socketflow"
)

func TestReplayWindowRequiresNewWholeFrameAfterOverflow(t *testing.T) {
	for _, tc := range []struct {
		name        string
		size, count int
	}{
		{"frame limit", 32, socketflow.DefaultTerminalFrames},
		{"wire overhead", socketflow.DefaultTerminalBytes / 4, 3},
		{"oversized first screen", socketflow.DefaultTerminalBytes + 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := make([]byte, tc.size)
			var frames []extterminal.Frame
			var used int
			var stale bool
			for seq := 1; seq <= tc.count+2; seq++ {
				next := extterminal.Frame{Seq: seq, Full: seq == 1}
				frames, used, stale = extterminal.KeepFrame(frames, used, next, raw)
				if seq <= tc.count {
					if stale || len(frames) != seq || used < len(raw)*seq {
						t.Fatalf("lost replay at frame %d, depth %d, bytes %d", seq, len(frames), used)
					}
				} else if !stale || frames != nil || used != 0 {
					t.Fatalf("kept an incomplete chain at frame %d", seq)
				}
			}
			reply := extterminal.ReplayReply{Status: extterminal.ReplayGone}
			reply.Fill("epoch", frames, "epoch", 1)
			if reply.Status != extterminal.ReplayGone || len(reply.Frames) != 0 {
				t.Fatal("incomplete replay was offered to a late viewer")
			}
			next := extterminal.Frame{Seq: tc.count + 3, Full: true}
			frames, used, stale = extterminal.KeepFrame(frames, used, next, []byte("{}"))
			if stale || len(frames) != 1 || frames[0] != next || used == 0 {
				t.Fatal("new whole frame did not restore replay")
			}
		})
	}
}
