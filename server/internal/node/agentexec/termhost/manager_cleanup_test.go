package termhost

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestTerminalLoopCancelsContextOnNaturalEnd(t *testing.T) {
	for _, replaced := range []bool{false, true} {
		name := "current"
		if replaced {
			name = "replaced"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				connection, disconnect := context.WithTimeout(context.Background(), 30*time.Second)
				defer disconnect()
				ctx, cancel := context.WithCancel(connection)
				defer cancel()
				stream := NewStream(cancel, nil)
				const id = "ended-session"
				d := newTestTerminals("")
				d.streams.Set(id, stream)
				var current *Stream
				var currentCtx context.Context
				if replaced {
					var stop context.CancelFunc
					currentCtx, stop = context.WithCancel(connection)
					defer stop()
					current = NewStream(stop, nil)
					// Registration precedes cancellation of the old stream in Streams.Set.
					d.streams.byID[id] = current
				}

				// The pane is gone: exhaust the real retry backoff while the connection stays live.
				d.manager().loop(ctx, id, stream)

				if err := connection.Err(); err != nil {
					t.Fatalf("observation did not end while the connection was live: %v", err)
				}
				if err := ctx.Err(); err != context.Canceled {
					t.Errorf("ended observation context = %v, want context.Canceled", err)
				}
				if got := d.streams.Of(id); got != current {
					t.Errorf("stream entry = %p, want %p", got, current)
				}
				if currentCtx != nil && currentCtx.Err() != nil {
					t.Errorf("replacement context was canceled: %v", currentCtx.Err())
				}
			})
		})
	}
}
