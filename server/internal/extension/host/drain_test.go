package host

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/rpc"
)

func serveDrainFixture() {
	release := make(chan struct{})
	_ = ext.Serve(context.Background(), os.Stdin, os.Stdout, ext.Program{
		ID: "demo", Version: "1.0.0",
		Namespaces: map[string]ext.Handler{"work": func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
			if err := os.WriteFile(os.Getenv("DRAIN_ENTERED"), nil, 0600); err != nil {
				return nil, err
			}
			select {
			case <-release:
			case <-ctx.Done():
			}
			return struct{}{}, nil
		}},
		Drain: func(ctx context.Context, req wire.DrainParams) (wire.DrainResult, error) {
			switch req.Reason {
			case "delayed":
				waitGate(os.Getenv("HOST_TEST_GATE_ADDR"))
			case "slow":
				<-ctx.Done()
				return wire.DrainResult{}, ctx.Err()
			case "unsupported":
				return wire.DrainResult{}, &ext.Error{Code: wire.ErrorCodeUnsupported, Message: "unsupported"}
			}
			if req.Action == wire.DrainActionResume {
				close(release)
				return wire.DrainResult{Resumed: true}, nil
			}
			return wire.DrainResult{Drained: true, SafeToCutover: true, Detail: req.Reason}, nil
		},
	})
}

func TestProcDrainSkipsStoppedLazyProc(t *testing.T) {
	s := spec(t, "rpc")
	s.OnCall = true
	p := Start(t.Context(), s)
	defer p.Stop()
	_, ok, err := p.Drain(t.Context(), extension.DrainParams{Action: extension.DrainActionDrain})
	state, _ := p.Status()
	if ok || err != nil || state != StateStopped || p.Generation() != 0 {
		t.Fatalf("lazy process changed: %v %v %s", ok, err, state)
	}
}

func TestProcDrainDoesNotStrike(t *testing.T) {
	for _, tc := range []struct{ mode, reason string }{{"rpc", "unknown"}, {"drain", "unsupported"}, {"drain", "slow"}} {
		t.Run(tc.reason, func(t *testing.T) {
			s := spec(t, tc.mode)
			s.Startup = true
			p := Start(t.Context(), s)
			defer p.Stop()
			waitState(t, p, StateRunning)
			gen := p.Generation()
			for range StrikesToKill + 1 {
				ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
				_, ok, err := p.Drain(ctx, extension.DrainParams{Action: extension.DrainActionDrain, Reason: tc.reason})
				cancel()
				if tc.reason == "slow" {
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("timeout: %v", err)
					}
				} else if ok || err != nil {
					t.Fatalf("unsupported: %v %v", ok, err)
				}
				p.mu.Lock()
				count := p.strikes.Count()
				p.mu.Unlock()
				if count != 0 || p.Generation() != gen || !p.Ready() {
					t.Fatalf("changed health, strikes=%d", count)
				}
			}
		})
	}
}

func TestProcDrainSupported(t *testing.T) {
	s := spec(t, "drain")
	s.Startup = true
	marker := t.TempDir() + "/entered"
	s.Env = append(s.Env, "DRAIN_ENTERED="+marker)
	s.RPCBounds = DefaultRPCLimits(s.ID, s.Logf)
	s.RPCBounds.Mode = rpc.LimitsEnforce
	s.RPCBounds.PendingCalls = 1
	p := Start(t.Context(), s)
	defer p.Stop()
	waitState(t, p, StateRunning)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- p.Call(ctx, "work.run", struct{}{}, nil) }()
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("business handler did not start")
		case <-time.After(10 * time.Millisecond):
		}
	}
	for _, action := range []extension.DrainAction{extension.DrainActionDrain, extension.DrainActionStatus, extension.DrainActionResume} {
		result, ok, err := p.Drain(ctx, extension.DrainParams{Action: action})
		if err != nil || !ok || result.Resumed != (action == extension.DrainActionResume) || result.Drained == result.Resumed {
			t.Fatalf("%s: %+v %v %v", action, result, ok, err)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestProcDrainLateReplyAfterResume(t *testing.T) {
	for _, action := range []extension.DrainAction{extension.DrainActionDrain, extension.DrainActionStatus} {
		t.Run(string(action), func(t *testing.T) {
			ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			s := spec(t, "drain")
			s.Startup = true
			s.Env = append(s.Env, "HOST_TEST_GATE_ADDR="+ln.Addr().String())
			p := Start(t.Context(), s)
			defer p.Stop()
			waitState(t, p, StateRunning)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if err := ln.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				res, ok, err := p.Drain(ctx, extension.DrainParams{Action: action, Reason: "delayed"})
				if err == nil && (!ok || !res.Drained) {
					err = errors.New("missing delayed drain reply")
				}
				done <- err
			}()
			conn, err := ln.Accept()
			if err != nil {
				t.Fatal(err)
			}
			// The old reply is still withheld when resume completes.
			resumed, ok, err := p.Drain(ctx, extension.DrainParams{Action: extension.DrainActionResume})
			conn.Close()
			if delayedErr := <-done; delayedErr != nil {
				t.Fatal(delayedErr)
			}
			if err != nil || !ok || !resumed.Resumed {
				t.Fatalf("resume: %+v %v", resumed, err)
			}
			shutdown := extension.DrainParams{Action: extension.DrainActionDrain, Reason: "manager_shutdown"}
			result, ok, err := p.Drain(ctx, shutdown)
			if err != nil || !ok || result.Detail != shutdown.Reason {
				t.Fatalf("shutdown skipped after resume: %+v %v", result, err)
			}
			result, ok, err = p.Drain(ctx, shutdown)
			if err != nil || !ok || !result.Drained || result.Detail != "" {
				t.Fatalf("redundant shutdown RPC: %+v %v", result, err)
			}
		})
	}
}
