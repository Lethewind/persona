package ext

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestDrainDispatch(t *testing.T) {
	ctx := t.Context()
	s := &server{}
	s.initialized.Store(true)
	raw := json.RawMessage(`{"action":"drain","timeout_ms":35,"reason":"upgrade"}`)
	_, err := s.handle(ctx, wire.MethodDrain, raw)
	var remote *Error
	if !errors.As(err, &remote) || remote.Code != wire.ErrorCodeUnknownMethod {
		t.Fatalf("unregistered drain: %v", err)
	}
	entered := make(chan struct{})
	done := make(chan struct{})
	release := make(chan struct{})
	defer func() { close(release); <-done }()
	s.prog.Namespaces = map[string]Handler{"work": func(context.Context, string, json.RawMessage) (any, error) {
		close(entered)
		<-release
		return nil, nil
	}}
	s.prog.Drain = func(_ context.Context, req wire.DrainParams) (wire.DrainResult, error) {
		if req.Action != wire.DrainActionDrain || req.TimeoutMS != 35 || req.Reason != "upgrade" {
			return wire.DrainResult{}, errors.New("unexpected request")
		}
		return wire.DrainResult{Drained: true, SafeToCutover: true}, nil
	}
	go func() { defer close(done); _, _ = s.handle(ctx, "work.run", nil) }()
	<-entered
	result := make(chan bool, 1)
	go func() {
		res, err := s.handle(ctx, wire.MethodDrain, raw)
		result <- err == nil && res == (wire.DrainResult{Drained: true, SafeToCutover: true})
	}()
	select {
	case ok := <-result:
		if !ok {
			t.Fatal("wrong drain result")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("drain blocked behind business handler")
	}
	for _, bad := range []string{`{"action":"invalid"}`, `{"action":"status","timeout_ms":-1}`, `{"action":false}`} {
		_, err := s.handle(ctx, wire.MethodDrain, json.RawMessage(bad))
		if !errors.As(err, &remote) || remote.Code != "invalid_params" {
			t.Fatalf("invalid request %s: %v", bad, err)
		}
	}
}

func TestDrainGateAdmission(t *testing.T) {
	var g DrainGate
	call := g.Handler()
	drain := wire.DrainParams{Action: wire.DrainActionDrain}
	if _, err := call(t.Context(), drain); err == nil {
		t.Fatal("accepted drain without negotiation")
	}
	g.Enable(true)
	finish, ok := g.Begin()
	if !ok {
		t.Fatal("admission initially paused")
	}
	if res, err := call(t.Context(), drain); err != nil || res.SafeToCutover || res.Drained {
		t.Fatalf("active: %+v %v", res, err)
	}
	if _, ok := g.Begin(); ok {
		t.Fatal("admitted new work")
	}
	finish()
	if res, err := call(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus}); err != nil || !res.Drained || !res.SafeToCutover {
		t.Fatalf("idle: %+v %v", res, err)
	}
	if res, err := call(t.Context(), wire.DrainParams{Action: wire.DrainActionResume}); err != nil || !res.Resumed {
		t.Fatalf("resume: %+v %v", res, err)
	}
	finish, ok = g.Begin()
	if !ok {
		t.Fatal("admission still paused")
	}
	finish()
}
