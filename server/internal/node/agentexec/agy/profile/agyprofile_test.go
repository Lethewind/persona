package profile_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestValidateChangeRejectsMissingID(t *testing.T) {
	validID := func(id string) bool { return id == "work" }
	for _, method := range []string{
		assistantwire.AgyProfilesAddRPC,
		assistantwire.AgyProfilesPatchRPC,
		assistantwire.AgyProfilesDeleteRPC,
	} {
		err := profile.ValidateChange(method, assistantwire.AgyProfileChange{}, validID)
		var rpcErr *rpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != "invalid_request" {
			t.Fatalf("%s with empty ID = %v, want invalid_request", method, err)
		}
	}
	if err := profile.ValidateChange(assistantwire.AgyProfilesPatchRPC, assistantwire.AgyProfileChange{PoolMode: assistantwire.AgyPoolExplicit}, validID); err != nil {
		t.Fatalf("explicit pool_mode patch rejected: %v", err)
	}
	err := profile.ValidateChange(assistantwire.AgyProfilesPatchRPC, assistantwire.AgyProfileChange{PoolMode: assistantwire.AgyPoolPooled}, validID)
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != "confirmation_required" {
		t.Fatalf("unconfirmed pooled patch = %v, want confirmation_required", err)
	}
}

func TestMapError(t *testing.T) {
	var rpcErr *rpc.Error
	if err := profile.MapError(profile.ErrExists); !errors.As(err, &rpcErr) || rpcErr.Code != "already_exists" {
		t.Fatalf("MapError(ErrExists) = %v, want already_exists", err)
	}
	if err := profile.MapError(profile.ErrNotFound); !errors.As(err, &rpcErr) || rpcErr.Code != "not_found" {
		t.Fatalf("MapError(ErrNotFound) = %v, want not_found", err)
	}
	other := errors.New("other error")
	if err := profile.MapError(other); !errors.Is(err, other) {
		t.Fatalf("MapError(other) = %v, want %v", err, other)
	}
	// Post-commit drain failures must keep ErrDrainAfterCommit even if wrapping a domain sentinel.
	postCommit := profile.WrapDrainAfterCommit(profile.ErrNotFound)
	if err := profile.MapError(postCommit); !errors.Is(err, profile.ErrDrainAfterCommit) {
		t.Fatalf("MapError(WrapDrainAfterCommit(ErrNotFound)) = %v, want ErrDrainAfterCommit preserved", err)
	}
}

func TestApplyRemoveExistenceAndLockOrder(t *testing.T) {
	type entry struct {
		id      string
		enabled bool
	}
	var locked, drained, cleaned bool
	lockFn := func() (io.Closer, error) { locked = true; return io.NopCloser(nil), nil }
	drainFn := func(string) error { drained = true; return nil }
	cleanFn := func() error { cleaned = true; return nil }
	writeFn := func([]entry) error { return nil }

	// Unregistered profile with allowUnregistered=false returns ErrNotFound without locking or draining.
	err := profile.ApplyRemove(
		[]entry{{id: "other", enabled: true}}, "missing", false,
		func() (bool, error) { return true, nil }, lockFn,
		func(e entry) string { return e.id }, func(e entry) bool { return e.enabled }, func(e *entry) { e.enabled = false },
		writeFn, drainFn, cleanFn,
	)
	if !errors.Is(err, profile.ErrNotFound) || locked || drained || cleaned {
		t.Fatalf("unregistered disallow = %v (locked=%v drained=%v cleaned=%v), want ErrNotFound with no side effects", err, locked, drained, cleaned)
	}

	// Non-ErrNotExist error from exists propagates instead of draining or returning ErrNotFound.
	permErr := errors.New("permission denied")
	err = profile.ApplyRemove(
		[]entry{{id: "other", enabled: true}}, "unreadable", true,
		func() (bool, error) { return false, permErr }, lockFn,
		func(e entry) string { return e.id }, func(e entry) bool { return e.enabled }, func(e *entry) { e.enabled = false },
		writeFn, drainFn, cleanFn,
	)
	if !errors.Is(err, permErr) || locked || drained || cleaned {
		t.Fatalf("exists error = %v (locked=%v drained=%v cleaned=%v), want %v with no side effects", err, locked, drained, cleaned, permErr)
	}

	// Unregistered profile with allowUnregistered=true and exists=true acquires lock and runs cleanup.
	err = profile.ApplyRemove(
		[]entry{{id: "other", enabled: true}}, "leftover", true,
		func() (bool, error) { return true, nil }, lockFn,
		func(e entry) string { return e.id }, func(e entry) bool { return e.enabled }, func(e *entry) { e.enabled = false },
		writeFn, drainFn, cleanFn,
	)
	if err != nil || !locked || !drained || !cleaned {
		t.Fatalf("unregistered cleanup = %v (locked=%v drained=%v cleaned=%v), want nil with lock+drain+clean", err, locked, drained, cleaned)
	}
}

func TestApplyRemovePreservesDrainAfterCommitOnCleanupAndFinalWriteFailure(t *testing.T) {
	type entry struct {
		id      string
		enabled bool
	}
	idOf := func(e entry) string { return e.id }
	isEnabled := func(e entry) bool { return e.enabled }
	disable := func(e *entry) { e.enabled = false }
	noopDrain := func(string) error { return nil }

	t.Run("enabled profile cleanup failure wraps ErrDrainAfterCommit", func(t *testing.T) {
		cleanErr := errors.New("cleanup permission denied")
		writes := 0
		err := profile.ApplyRemove(
			[]entry{{id: "work", enabled: true}}, "work", false,
			nil, nil, idOf, isEnabled, disable,
			func([]entry) error { writes++; return nil },
			noopDrain,
			func() error { return cleanErr },
		)
		if writes != 1 || !errors.Is(err, profile.ErrDrainAfterCommit) || !errors.Is(err, cleanErr) {
			t.Fatalf("cleanup failure after disable = %v (writes=%d), want ErrDrainAfterCommit wrapping %v", err, writes, cleanErr)
		}
	})

	t.Run("enabled profile final write failure wraps ErrDrainAfterCommit", func(t *testing.T) {
		finalErr := errors.New("disk full")
		writes := 0
		err := profile.ApplyRemove(
			[]entry{{id: "work", enabled: true}}, "work", false,
			nil, nil, idOf, isEnabled, disable,
			func([]entry) error {
				writes++
				if writes == 2 {
					return finalErr
				}
				return nil
			},
			noopDrain,
			func() error { return nil },
		)
		if writes != 2 || !errors.Is(err, profile.ErrDrainAfterCommit) || !errors.Is(err, finalErr) {
			t.Fatalf("final write failure after disable = %v (writes=%d), want ErrDrainAfterCommit wrapping %v", err, writes, finalErr)
		}
	})

	t.Run("already-disabled profile errors stay unwrapped", func(t *testing.T) {
		cleanErr := errors.New("cleanup failed")
		err := profile.ApplyRemove(
			[]entry{{id: "work", enabled: false}}, "work", false,
			nil, nil, idOf, isEnabled, disable,
			func([]entry) error { return nil },
			noopDrain,
			func() error { return cleanErr },
		)
		if !errors.Is(err, cleanErr) || errors.Is(err, profile.ErrDrainAfterCommit) {
			t.Fatalf("already-disabled cleanup failure = %v, want bare %v without ErrDrainAfterCommit", err, cleanErr)
		}

		finalErr := errors.New("final write failed")
		err = profile.ApplyRemove(
			[]entry{{id: "work", enabled: false}}, "work", false,
			nil, nil, idOf, isEnabled, disable,
			func([]entry) error { return finalErr },
			noopDrain,
			func() error { return nil },
		)
		if !errors.Is(err, finalErr) || errors.Is(err, profile.ErrDrainAfterCommit) {
			t.Fatalf("already-disabled final write failure = %v, want bare %v without ErrDrainAfterCommit", err, finalErr)
		}
	})
}

func TestApplyPatchDrainsAfterPersistingDisabled(t *testing.T) {
	type entry struct {
		id      string
		name    string
		enabled bool
	}
	stored := []entry{{id: "work", name: "Work", enabled: true}}
	persistedEnabled := true
	failed := errors.New("drain failed")
	var drainCalls atomic.Int32
	write := func(next []entry) error {
		stored = next
		persistedEnabled = next[0].enabled
		return nil
	}
	drain := func(id string) error {
		drainCalls.Add(1)
		if id != "work" {
			t.Fatalf("drain id = %q, want work", id)
		}
		if persistedEnabled {
			t.Fatal("profile was still enabled when drain ran")
		}
		if drainCalls.Load() == 1 {
			return failed
		}
		return nil
	}

	err := profile.ApplyPatch(
		stored,
		assistantwire.AgyProfileChange{ID: "work", Enabled: proto.BoolFalse},
		func(e entry) string { return e.id },
		func(e *entry, s string) { e.name = s },
		func(e *entry, b bool) { e.enabled = b },
		write,
		drain,
	)
	if !errors.Is(err, failed) || !errors.Is(err, profile.ErrDrainAfterCommit) {
		t.Fatalf("first disable err = %v, want %v wrapped with ErrDrainAfterCommit", err, failed)
	}
	if persistedEnabled {
		t.Fatal("disable patch did not persist enabled=false before draining")
	}
	if err := profile.ApplyPatch(
		stored,
		assistantwire.AgyProfileChange{ID: "work", Enabled: proto.BoolFalse},
		func(e entry) string { return e.id },
		func(e *entry, s string) { e.name = s },
		func(e *entry, b bool) { e.enabled = b },
		write,
		drain,
	); err != nil {
		t.Fatalf("retry disable err = %v", err)
	}
	if drainCalls.Load() != 2 {
		t.Fatalf("drain calls = %d, want 2", drainCalls.Load())
	}

	// Renaming or re-enabling must not invoke drain.
	renamed := "Renamed"
	if err := profile.ApplyPatch(
		stored,
		assistantwire.AgyProfileChange{ID: "work", DisplayName: &renamed, Enabled: proto.BoolTrue},
		func(e entry) string { return e.id },
		func(e *entry, s string) { e.name = s },
		func(e *entry, b bool) { e.enabled = b },
		write,
		drain,
	); err != nil {
		t.Fatalf("rename+enable err = %v", err)
	}
	if drainCalls.Load() != 2 || stored[0].name != "Renamed" || !stored[0].enabled {
		t.Fatalf("unexpected state after rename+enable: calls=%d entry=%+v", drainCalls.Load(), stored[0])
	}
}

func TestDrainPeersAttemptsAllLocalRuntimes(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	var drainedCount atomic.Int32
	healthyServer := rpc.New("healthy-srv", c2)
	healthyServer.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == "runtime.profile_drain" {
			var p struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(raw, &p) == nil && p.ID == "agy@work" {
				drainedCount.Add(1)
			}
			return map[string]bool{"drained": true}, nil
		}
		return nil, nil
	}
	healthyClient := rpc.New("healthy-cli", c1)

	b1, b2 := net.Pipe()
	defer b1.Close()
	defer b2.Close()
	badServer := rpc.New("bad-srv", b2)
	badServer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		return map[string]bool{"drained": false}, nil
	}
	badClient := rpc.New("bad-cli", b1)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = healthyServer.Serve(ctx, c2) }()
	go func() { _ = healthyClient.Serve(ctx, c1) }()
	go func() { _ = badServer.Serve(ctx, b2) }()
	go func() { _ = badClient.Serve(ctx, b1) }()

	peers := []*rpc.Peer{nil, badClient, healthyClient}
	const rounds = 16
	for range rounds {
		if err := profile.DrainPeers(ctx, peers, "agy@work"); err == nil {
			t.Fatal("expected drain error when sibling runtimes fail")
		}
	}
	if got := drainedCount.Load(); got != rounds {
		t.Fatalf("healthy runtime drained %d/%d times; DrainPeers aborted early on failing sibling", got, rounds)
	}
}

func TestWithLaunchersProjectsEnabledProfilesWithoutRunHere(t *testing.T) {
	home := t.TempDir()
	base := []proto.Launcher{
		{Name: "agy", Agent: "agy", Source: "zshrc", RunHere: true},
		{Name: "agy@stale", Agent: "agy", Source: "agy-profile", RunHere: true},
	}
	if got := profile.WithLaunchers(home, base, true, true); len(got) != len(base) {
		t.Fatalf("empty registry changed launchers: %+v", got)
	}
	if err := profile.AddAgyProfile(home, "zeta", "Zeta", 20); err != nil {
		t.Fatal(err)
	}
	if err := profile.AddAgyProfile(home, "alpha", "Alpha", 10); err != nil {
		t.Fatal(err)
	}
	got := profile.WithLaunchers(home, base, true, false)
	if len(got) != 3 {
		t.Fatalf("projected launchers = %+v, want 3 rows", got)
	}
	if got[0].Name != "agy" || !got[0].RunHere {
		t.Fatalf("base agy launcher changed: %+v", got[0])
	}
	if got[1].Name != "agy@alpha" || got[1].ProfileID != "alpha" || got[1].RunHere || !got[1].EnforceReadonly {
		t.Fatalf("first managed profile = %+v, want agy@alpha with RunHere=false and EnforceReadonly=true", got[1])
	}
	if got[2].Name != "agy@zeta" || got[2].ProfileID != "zeta" || got[2].RunHere {
		t.Fatalf("second managed profile = %+v, want agy@zeta with RunHere=false", got[2])
	}
	if got[1].BuiltinCompanion || got[1].InboxPolicy {
		t.Fatal("a registered profile alone cannot attest Inbox isolation")
	}
	verified := profile.WithLaunchers(home, base, false, true)
	if verified[0] != base[0] {
		t.Fatal("shell launcher inherited companion capabilities")
	}
	for _, l := range verified[1:] {
		if !l.IsAgyProfile() || !l.Assistant || !l.BuiltinCompanion || !l.InboxPolicy || l.EnforceReadonly {
			t.Fatalf("incorrect managed profile capabilities: %+v", l)
		}
	}
}
