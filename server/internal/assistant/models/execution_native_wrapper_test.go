package models

import (
	"context"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// nativeWrapperService is a component on a hub with computer "box", whose own claude and codex are wrappers of the
// same name that set a Base URL, and computer "other", which has only a differently named Claude wrapper. managed adds
// Persona-managed launchers.
func nativeWrapperService(t *testing.T, managed ...StoredLauncher) *Component {
	t.Helper()
	f := newFakeHub().withMachine()
	f.devices = []assistantwire.Device{
		{ID: "box", Name: "Workstation", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
		{ID: "other", Name: "Worker", Online: true, Reachable: true},
	}
	f.zshrc = map[string][]proto.Launcher{
		"box": {
			{Name: "claude", Agent: "claude", Source: "zshrc", BaseURL: "https://gw.example.com"},
			{Name: "codex", Agent: "codex", Source: "zshrc", BaseURL: "https://gw.example.com/v1"},
		},
		"other": {{Name: "claude-gw", Agent: "claude", Source: "zshrc", BaseURL: "https://gw.example.com"}},
	}
	s := newServiceOn(t, f, &platformtest.MemStore{})
	ctx := context.Background()
	if err := s.host.Store().PutSetting(ctx, LaunchersZshrcKey, f.zshrc); err != nil {
		t.Fatal(err)
	}
	if len(managed) > 0 {
		if err := s.host.Store().PutSetting(ctx, LaunchersManagedKey, managed); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// A computer whose own claude or codex is a wrapper that sets a Base URL still runs that runtime as it does by
// default: it keeps the wrapper's shell channel and alias, and also serves native:<runtime>, run by the same launcher.
func TestWrapperNamedAsRuntimeServesNativeChannel(t *testing.T) {
	s := nativeWrapperService(t)
	d := s.ExecDeclOf(context.Background(), true, "", nil)

	mr := d.Machines["box"]
	for _, rt := range []string{"claude", "codex"} {
		native, shell := proto.NativeChannel(rt), proto.ShellChannel(rt)
		if !slices.Contains(mr.Channels, native) || !slices.Contains(mr.Channels, shell) {
			t.Fatalf("box channels = %v, want %s and %s", mr.Channels, native, shell)
		}
		if ch, ok := d.Channels[native]; !ok || ch.Kind != proto.ChannelNative || ch.Runtime != rt {
			t.Fatalf("%s = %+v (ok=%v)", native, ch, ok)
		}
		// The wrapper's alias keeps the shell channel what already names it uses.
		if al, ok := d.Alias(rt); !ok || al.Spec.Channel != shell {
			t.Fatalf("%s alias = %+v (ok=%v), want %s", rt, al, ok, shell)
		}
		if got := d.launcherFor(rt, native); got != rt {
			t.Fatalf("launcherFor(%s, %s) = %q, want %q", rt, native, got, rt)
		}
		spec := proto.ExecutionSpec{Runtime: rt, Channel: native}
		if v := d.Judge(spec, "box"); v.Blocked() {
			t.Fatalf("judge %s on box = %+v, want it to run", native, v.Reasons)
		}
		out, ok := d.ExecTurnOn(spec, "box")
		if !ok || out.Launcher != rt {
			t.Fatalf("turn %s on box = %+v (ok=%v), want launcher %s", native, out, ok, rt)
		}
	}

	// A wrapper named otherwise is a shell launcher of its own: it gives its computer no native channel.
	other := d.Machines["other"]
	if slices.Contains(other.Channels, proto.NativeChannel("claude")) {
		t.Fatalf("other channels = %v, want no native:claude", other.Channels)
	}
	if v := d.Judge(proto.ExecutionSpec{Runtime: "claude", Channel: proto.NativeChannel("claude")}, "other"); !v.Blocked() {
		t.Fatal("native:claude on other should not run")
	}
}

// A Persona-managed launcher that owns the runtime's name is a gateway Persona injects, not the machine default: a
// computer's same-named wrapper does not turn into native:<runtime> under it, and native:<runtime> never resolves to it.
func TestManagedLauncherNamedAsRuntimeIsNotMachineDefault(t *testing.T) {
	s := nativeWrapperService(t, StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{Name: "codex", Agent: "codex", BaseURL: "https://gw.example.com/v1"},
		Share:           ShareAll,
	})
	d := s.ExecDeclOf(context.Background(), true, "", nil)

	if slices.Contains(d.Machines["box"].Channels, proto.NativeChannel("codex")) {
		t.Fatalf("box channels = %v, want no native:codex under a managed codex", d.Machines["box"].Channels)
	}
	if got := d.launcherFor("codex", proto.NativeChannel("codex")); got != "" {
		t.Fatalf("launcherFor(codex, native:codex) = %q, want none", got)
	}
	// The unmanaged claude wrapper on the same computer is unaffected.
	if !slices.Contains(d.Machines["box"].Channels, proto.NativeChannel("claude")) {
		t.Fatalf("box channels = %v, want native:claude", d.Machines["box"].Channels)
	}
}
