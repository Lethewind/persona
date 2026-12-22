package imessage

import (
	"context"
	"encoding/json"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/imessage/reader"
)

func TestRemoteCheckWakesWatchOnTransitionToOk(t *testing.T) {
	var state atomic.Value
	state.Store(wire.ConnectorStateOk)

	c := NewRemote("mac-1", "Mac", func(_ context.Context, method string, _ any, out any) error {
		if method != "connector.list" {
			t.Fatalf("unexpected method %q", method)
		}
		raw, err := json.Marshal(map[string]any{
			"connectors": []map[string]any{{
				"id":     ID,
				"status": state.Load().(string),
			}},
		})
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	})

	// Initial state is ConnectorStateError; transitioning to ok must wake Watch.
	c.Check(t.Context())
	if got := c.Status(t.Context()).State; got != wire.ConnectorStateOk {
		t.Fatalf("status = %q, want %q", got, wire.ConnectorStateOk)
	}
	select {
	case <-c.watchNow:
	default:
		t.Fatal("Check transitioning error -> ok did not wake Watch")
	}

	// Staying ok should not emit spurious wakeups.
	c.Check(t.Context())
	select {
	case <-c.watchNow:
		t.Fatal("Check staying ok unexpectedly woke Watch")
	default:
	}

	// Transitioning ok -> error -> ok must wake Watch again.
	state.Store(wire.ConnectorStateError)
	c.Check(t.Context())
	select {
	case <-c.watchNow:
		t.Fatal("Check transitioning ok -> error unexpectedly woke Watch")
	default:
	}

	state.Store(wire.ConnectorStateOk)
	c.Check(t.Context())
	select {
	case <-c.watchNow:
	default:
		t.Fatal("Check recovering error -> ok did not wake Watch")
	}
}

func TestRemoteWatchPollsAfterCheckTransitionsToOk(t *testing.T) {
	looked := make(chan struct{}, 1)
	now := time.Now().UTC()
	c := NewRemote("mac-1", "Mac", func(_ context.Context, method string, _ any, out any) error {
		switch method {
		case "connector.list":
			raw, _ := json.Marshal(map[string]any{
				"connectors": []map[string]any{{
					"id":     ID,
					"status": wire.ConnectorStateOk,
				}},
			})
			return json.Unmarshal(raw, out)
		case "connector.chats":
			select {
			case looked <- struct{}{}:
			default:
			}
			page := reader.ChatsPage{Chats: []reader.Chat{{ID: "imessage-000000000001", Name: "Alice", Last: now}}}
			raw, _ := json.Marshal(page)
			return json.Unmarshal(raw, out)
		default:
			t.Fatalf("unexpected method %q", method)
			return nil
		}
	})

	// Pre-load one wake token so Watch enters its select loop once before Check runs.
	c.watchNow <- struct{}{}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- c.Watch(ctx, func(string) {}) }()
	defer func() {
		cancel()
		<-done
	}()

	for len(c.watchNow) > 0 {
		runtime.Gosched()
	}

	c.Check(ctx)

	select {
	case <-looked:
	case <-time.After(2 * time.Second):
		t.Fatal("Watch did not poll promptly after Check transitioned state to ok")
	}
}
