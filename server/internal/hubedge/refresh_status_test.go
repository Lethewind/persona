package hubedge

import (
	"context"
	"errors"
	"io"
	"testing"
)

func TestRefreshStatusRetryBeforeRequestOnly(t *testing.T) {
	var reads int
	got, err := readRefreshStatus(t.Context(), "control", func(path string) (Msg, error) {
		reads++
		if reads == 1 {
			return Msg{}, io.ErrUnexpectedEOF
		}
		return Msg{T: MsgStatus, Slot: "a"}, nil
	})
	if err != nil || reads != 2 || got.Slot != "a" {
		t.Fatalf("after reconnect: reads=%d status=%+v err=%v", reads, got, err)
	}
	reads = 0
	_, err = readRefreshStatus(t.Context(), "control", func(string) (Msg, error) { reads++; return Msg{}, ErrNoEdge })
	if !errors.Is(err, ErrNoEdge) || reads != 3 {
		t.Fatalf("missing edge: %d attempts, %v", reads, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reads = 0
	_, err = readRefreshStatus(ctx, "control", func(string) (Msg, error) { reads++; cancel(); return Msg{}, io.EOF })
	if !errors.Is(err, context.Canceled) || reads != 1 {
		t.Fatalf("canceled: %d attempts, %v", reads, err)
	}
}
