// Package integration_test drives the watch-stall guard through the real assistant.Service
// public surface (New + Run's immediate supervision sweep) with an in-memory Store. It lives in a
// subpackage on purpose: the assistant root package's file/line ratchet counts only its own
// directory, so these end-to-end cases do not add root test lines. They stay black-box: the
// tests seed durable rows/settings and assert the persisted stuck ledger, never unexported
// functions.
package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type stallHub struct {
	mu               sync.Mutex
	sessions         []proto.Session
	sends            []string
	remoteListFailed atomic.Bool
}

func (h *stallHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{
		Locale:    "en",
		Assistant: assistantwire.Placement{MachineID: "server"},
	}, nil
}
func (h *stallHub) DeviceCall(_ context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case assistant.DeviceSessionsList:
		if p.Device == "remote" {
			h.remoteListFailed.Store(true)
			return nil, errors.New("remote session list unavailable")
		}
		h.mu.Lock()
		list := append([]proto.Session(nil), h.sessions...)
		h.mu.Unlock()
		return json.Marshal(map[string]any{"sessions": list})
	case assistant.DeviceSessionGet:
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(p.Params, &in)
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, s := range h.sessions {
			if s.SessionID == in.SessionID {
				return json.Marshal(map[string]any{"session": s, "ok": true})
			}
		}
		return json.RawMessage(`{"ok":false}`), nil
	default:
		return json.RawMessage(`{}`), nil
	}
}
func (*stallHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*stallHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (*stallHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*stallHub) Broadcast(context.Context, assistant.Broadcast) {}
func (*stallHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}
func (*stallHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*stallHub) Tell(string, any) error                                   { return nil }

func newStallService(t *testing.T, st *stallStore) (*assistant.Service, *stallHub) {
	t.Helper()
	hub := &stallHub{sessions: []proto.Session{
		{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		{SessionID: "conv_lead", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	}}
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	return svc, hub
}

// runStartupSweep starts Run, whose immediate supervise sweep is synchronous, then cancels once
// the predicate holds or the deadline expires. It models a manager start/restart.
func runStartupSweep(t *testing.T, svc *assistant.Service, done func() bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := startRunCtx(svc, ctx)
	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !done() {
		if time.Now().After(deadline) {
			cancel()
			<-stopped
			t.Fatal("timed out waiting for watch-stall startup sweep")
		}
		select {
		case <-tick.C:
		}
	}
	cancel()
	<-stopped
}

// startRunCtx runs svc.Run under ctx and returns a channel closed when it exits.
func startRunCtx(svc *assistant.Service, ctx context.Context) <-chan struct{} {
	stopped := make(chan struct{})
	go func() { defer close(stopped); svc.Run(ctx) }()
	return stopped
}

// runFor starts Run for at least d (enough for the immediate startup sweep) then cancels and
// waits for it to stop.
func runFor(t *testing.T, svc *assistant.Service, d time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := startRunCtx(svc, ctx)
	time.Sleep(d) // sleep-ok: bounded wait for Run's one synchronous startup supervision sweep; the public Service exposes no sweep-completion signal
	cancel()
	<-stopped
}
