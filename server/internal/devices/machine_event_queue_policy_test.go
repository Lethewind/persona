package devices

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestEventQueueOverflowKeepsQueuedStateWrite(t *testing.T) {
	const stateA = `{"session_id":"A","state":{"launcher":"claude","cwd":"/work/a"}}`
	type delivery struct{ event, params string }
	var got []delivery
	var logs []string
	q := &machineEventQueue{
		maxDepth:  1,
		drainWait: eventQueueDrainWait,
		wake:      make(chan struct{}, 1),
		handle: func(_ *rpc.Peer, event string, params json.RawMessage) {
			got = append(got, delivery{event, string(params)})
		},
		logf: func(format string, args ...any) {
			logs = append(logs, fmt.Sprintf(format, args...))
		},
	}

	if !q.enqueue(nil, "state.put", json.RawMessage(stateA)) {
		t.Fatal("live queue refused state.put(A)")
	}
	if !q.enqueue(nil, "sessions.revs", json.RawMessage(`{}`)) {
		t.Fatal("live queue sent sessions.revs to the synchronous fallback")
	}
	q.drain()
	flushed := q.flush(t.Context())
	want := []delivery{{"state.put", stateA}}
	if !flushed || !slices.Equal(got, want) {
		t.Fatalf("drain dispatched %v, want %v (flush=%t)", got, want, flushed)
	}
	if dropped := q.dropped.Load(); dropped != 1 {
		t.Fatalf("dropped = %d, want 1", dropped)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "dropped \"sessions.revs\" (total dropped=1)") {
		t.Fatalf("drop logs = %q, want one entry reporting sessions.revs", logs)
	}
}

func TestEventQueueOverflowStateLoadReadsPersistedWrite(t *testing.T) {
	t.Setenv(EnvAsyncEventQueue, "1")
	synctest.Test(t, func(t *testing.T) {
		store := newBlockingSettingsStore()
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		devices := New(Options{
			Hub:   &fakeHost{},
			Store: store,
			OnEvent: func(_ string, event string, _ json.RawMessage) bool {
				if event != "slow.gate" {
					return false
				}
				select {
				case entered <- struct{}{}:
				default:
				}
				<-release
				return true
			},
		})
		m := newMachine(devices, MachineConfig{ID: "box-overflow", Kind: "ssh"})
		m.ctx, m.stop = context.WithCancel(t.Context())
		defer m.stop()

		releaseGate := sync.OnceFunc(func() { close(release) })
		defer releaseGate()

		queue := m.ensureEventQueue()
		queue.mu.Lock()
		queue.maxDepth = 1
		queue.mu.Unlock()

		// Keep the real worker busy so subsequent arrivals see a stable full session queue.
		m.dispatchPeerEvent(nil, "slow.gate", json.RawMessage(`{}`))
		synctest.Wait()
		select {
		case <-entered:
		default:
			t.Fatal("worker did not reach the slow event gate")
		}
		m.dispatchPeerEvent(nil, "state.put", json.RawMessage(`{"session_id":"A","state":{"launcher":"claude","cwd":"/work/a"}}`))
		// Droppable session telemetry must be discarded rather than evicting state.put.
		m.dispatchPeerEvent(nil, "sessions.revs", json.RawMessage(`{"revs":{"A":2}}`))
		// Health readings live in their own latest-wins lane: they keep state.put intact AND survive (#32292).
		sample := json.RawMessage(fmt.Sprintf(`{"sample":{"t":%d}}`, time.Now().Unix()))
		m.dispatchPeerEvent(nil, "metrics", sample)

		type loadResult struct {
			sessions map[string]db.NodeSession
			err      error
		}
		loaded := make(chan loadResult, 1)
		go func() {
			reply, err := m.onRequest(t.Context(), "state.load", nil)
			body, _ := reply.(map[string]any)
			sessions, _ := body["sessions"].(map[string]db.NodeSession)
			loaded <- loadResult{sessions, err}
		}()
		synctest.Wait()
		select {
		case got := <-loaded:
			t.Fatalf("state.load passed the queue while the worker was held: %+v", got)
		default:
		}

		releaseGate()
		synctest.Wait()
		select {
		case got := <-loaded:
			if got.err != nil || got.sessions["A"].Cwd != "/work/a" {
				t.Fatalf("state.load did not read persisted state A: %+v", got)
			}
		default:
			t.Fatal("state.load still waiting after the worker completed")
		}
		if dropped := queue.dropped.Load(); dropped != 1 {
			t.Fatalf("dropped = %d, want 1 (sessions.revs)", dropped)
		}
		if got := devices.metrics.now(m.cfg.ID, time.Now()); got == nil {
			t.Fatal("latest health reading did not reach the manager after worker unblocked")
		}
	})
}
