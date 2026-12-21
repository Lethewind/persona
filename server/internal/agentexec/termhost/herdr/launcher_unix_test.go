//go:build !windows

package herdr

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"pgregory.net/rapid"
)

// These are the deep platform tests for the systemd/process launcher. They
// live in package herdr (internal) so they can inject LauncherOps whose fields
// are unexported; the node package only exercises the launcher through its
// exported seams.

type recordedSystemctlCall struct {
	bin  string
	args []string
}

type recordedProcessStart struct {
	argv       []string
	env        []string
	dir        string
	logPath    string
	viaSystemd bool
}

type fakeHerdrLauncher struct {
	hasSystemdUser bool
	version        int // systemd's, 0: not asked
	bins           map[string]string
	runSystemctlFn func(ctx context.Context, bin string, args ...string) ([]byte, error)
	startProcessFn func(argv, env []string, dir, logPath string, viaSystemd bool) (<-chan error, error)

	mu              sync.Mutex
	systemctlCalls  []recordedSystemctlCall
	processStarts   []recordedProcessStart
	lookPathQueries []string
}

func (f *fakeHerdrLauncher) ops() LauncherOps {
	ops := f.baseOps()
	if f.version != 0 {
		ops.systemdVersion = func() int { return f.version }
	}
	return ops
}

func (f *fakeHerdrLauncher) baseOps() LauncherOps {
	return LauncherOps{
		hasSystemdUser: func() bool { return f.hasSystemdUser },
		lookPath: func(file string) (string, error) {
			f.mu.Lock()
			f.lookPathQueries = append(f.lookPathQueries, file)
			f.mu.Unlock()
			if p, ok := f.bins[file]; ok {
				return p, nil
			}
			return "", os.ErrNotExist
		},
		runSystemctl: func(ctx context.Context, bin string, args ...string) ([]byte, error) {
			f.mu.Lock()
			f.systemctlCalls = append(f.systemctlCalls, recordedSystemctlCall{bin: bin, args: slices.Clone(args)})
			f.mu.Unlock()
			if f.runSystemctlFn != nil {
				return f.runSystemctlFn(ctx, bin, args...)
			}
			return nil, nil
		},
		startProcess: func(argv, env []string, dir, logPath string, viaSystemd bool) (<-chan error, error) {
			f.mu.Lock()
			f.processStarts = append(f.processStarts, recordedProcessStart{
				argv:       slices.Clone(argv),
				env:        slices.Clone(env),
				dir:        dir,
				logPath:    logPath,
				viaSystemd: viaSystemd,
			})
			f.mu.Unlock()
			if f.startProcessFn != nil {
				return f.startProcessFn(argv, env, dir, logPath, viaSystemd)
			}
			return make(chan error, 1), nil
		},
	}
}

func (f *fakeHerdrLauncher) calls() []recordedSystemctlCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.systemctlCalls)
}

func (f *fakeHerdrLauncher) starts() []recordedProcessStart {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.processStarts)
}

func setDefaultHerdrEnv(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("PERSONA_HOME", "")
	t.Setenv("HERDR_SESSION", "")
	t.Setenv("HERDR_SOCKET_PATH", "")
}

func TestParseSystemdUnitState(t *testing.T) {
	cases := []struct {
		name             string
		out              string
		wantOK           bool
		wantManaged      bool
		wantActiveOrInit bool
	}{
		{
			name:             "enabled inactive",
			out:              "LoadState=loaded\nActiveState=inactive\nUnitFileState=enabled\n",
			wantOK:           true,
			wantManaged:      true,
			wantActiveOrInit: false,
		},
		{
			name:             "static failed",
			out:              "LoadState=loaded\nActiveState=failed\nUnitFileState=static\n",
			wantOK:           true,
			wantManaged:      true,
			wantActiveOrInit: false,
		},
		{
			name:             "enabled-runtime deactivating",
			out:              "LoadState=loaded\nActiveState=deactivating\nUnitFileState=enabled-runtime\n",
			wantOK:           true,
			wantManaged:      true,
			wantActiveOrInit: false,
		},
		{
			name:             "enabled activating",
			out:              "LoadState=loaded\nActiveState=activating\nUnitFileState=enabled\n",
			wantOK:           true,
			wantManaged:      true,
			wantActiveOrInit: true,
		},
		{
			name:             "enabled active",
			out:              "LoadState=loaded\nActiveState=active\nUnitFileState=enabled\n",
			wantOK:           true,
			wantManaged:      true,
			wantActiveOrInit: true,
		},
		{
			name:             "disabled but activating",
			out:              "LoadState=loaded\nActiveState=activating\nUnitFileState=disabled\n",
			wantOK:           true,
			wantManaged:      true,
			wantActiveOrInit: true,
		},
		{
			name:             "disabled and inactive",
			out:              "LoadState=loaded\nActiveState=inactive\nUnitFileState=disabled\n",
			wantOK:           true,
			wantManaged:      false,
			wantActiveOrInit: false,
		},
		{
			name:             "not-found",
			out:              "LoadState=not-found\nActiveState=inactive\nUnitFileState=\n",
			wantOK:           true,
			wantManaged:      false,
			wantActiveOrInit: false,
		},
		{
			name:             "masked",
			out:              "LoadState=masked\nActiveState=inactive\nUnitFileState=masked\n",
			wantOK:           true,
			wantManaged:      false,
			wantActiveOrInit: false,
		},
		{
			name:   "empty output",
			out:    "",
			wantOK: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, ok := ParseSystemdUnitState(tc.out)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if got := st.Managed(); got != tc.wantManaged {
				t.Fatalf("Managed() = %v, want %v (state=%+v)", got, tc.wantManaged, st)
			}
			if got := st.ActiveOrStarting(); got != tc.wantActiveOrInit {
				t.Fatalf("ActiveOrStarting() = %v, want %v (state=%+v)", got, tc.wantActiveOrInit, st)
			}
		})
	}
}

func TestLaunchServerWithDelegatesToManagedSystemdUnit(t *testing.T) {
	cases := []struct {
		name          string
		unitFileState string
		activeState   string
	}{
		{name: "enabled inactive", unitFileState: "enabled", activeState: "inactive"},
		{name: "enabled failed", unitFileState: "enabled", activeState: "failed"},
		{name: "enabled deactivating", unitFileState: "enabled", activeState: "deactivating"},
		{name: "static inactive", unitFileState: "static", activeState: "inactive"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setDefaultHerdrEnv(t)
			fake := &fakeHerdrLauncher{
				hasSystemdUser: true,
				bins: map[string]string{
					"systemctl":   "/usr/bin/systemctl",
					"systemd-run": "/usr/bin/systemd-run",
				},
				runSystemctlFn: func(_ context.Context, _ string, args ...string) ([]byte, error) {
					if slices.Contains(args, "show") {
						return []byte("LoadState=loaded\nUnitFileState=" + tc.unitFileState + "\nActiveState=" + tc.activeState + "\n"), nil
					}
					return nil, nil
				},
			}
			exited, err := LaunchServerWith(context.Background(), "/opt/bin/herdr", "/tmp/herdr.sock", fake.ops())
			if err != nil {
				t.Fatalf("LaunchServerWith: %v", err)
			}
			if exited != nil {
				t.Fatalf("exited channel = %v, want nil when delegated to systemd unit", exited)
			}
			if starts := fake.starts(); len(starts) != 0 {
				t.Fatalf("fallback process started despite managed systemd unit: %+v", starts)
			}
			calls := fake.calls()
			if len(calls) != 2 {
				t.Fatalf("systemctl calls = %+v, want 2 (show + start)", calls)
			}
			wantShow := []string{"--user", "show", "-p", "LoadState", "-p", "UnitFileState", "-p", "ActiveState", "--", ServiceUnit}
			if !slices.Equal(calls[0].args, wantShow) {
				t.Fatalf("show args = %q, want %q", calls[0].args, wantShow)
			}
			wantStart := []string{"--user", "start", ServiceUnit}
			if !slices.Equal(calls[1].args, wantStart) {
				t.Fatalf("start args = %q, want %q", calls[1].args, wantStart)
			}
		})
	}
}

func TestLaunchServerWithSkipsAlreadyActiveOrActivatingUnit(t *testing.T) {
	cases := []struct {
		name          string
		unitFileState string
		activeState   string
	}{
		{name: "enabled activating", unitFileState: "enabled", activeState: "activating"},
		{name: "enabled active", unitFileState: "enabled", activeState: "active"},
		{name: "enabled reloading", unitFileState: "enabled", activeState: "reloading"},
		{name: "enabled refreshing", unitFileState: "enabled", activeState: "refreshing"},
		{name: "disabled activating", unitFileState: "disabled", activeState: "activating"},
		{name: "disabled active", unitFileState: "disabled", activeState: "active"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setDefaultHerdrEnv(t)
			fake := &fakeHerdrLauncher{
				hasSystemdUser: true,
				bins: map[string]string{
					"systemctl":   "/usr/bin/systemctl",
					"systemd-run": "/usr/bin/systemd-run",
				},
				runSystemctlFn: func(_ context.Context, _ string, args ...string) ([]byte, error) {
					if slices.Contains(args, "show") {
						return []byte("LoadState=loaded\nUnitFileState=" + tc.unitFileState + "\nActiveState=" + tc.activeState + "\n"), nil
					}
					t.Errorf("unexpected systemctl call: %q", args)
					return nil, nil
				},
			}
			exited, err := LaunchServerWith(context.Background(), "/opt/bin/herdr", "/tmp/herdr.sock", fake.ops())
			if err != nil {
				t.Fatalf("LaunchServerWith: %v", err)
			}
			if exited != nil {
				t.Fatalf("exited channel = %v, want nil", exited)
			}
			if calls := fake.calls(); len(calls) != 1 {
				t.Fatalf("systemctl calls = %+v, want only 1 show probe", calls)
			}
			if starts := fake.starts(); len(starts) != 0 {
				t.Fatalf("fallback process started while unit %s: %+v", tc.activeState, starts)
			}
		})
	}
}

func TestLaunchServerWithManagedUnitErrorsDoNotFallback(t *testing.T) {
	t.Run("systemctl start failure returns error without systemd-run", func(t *testing.T) {
		setDefaultHerdrEnv(t)
		fake := &fakeHerdrLauncher{
			hasSystemdUser: true,
			bins: map[string]string{
				"systemctl":   "/usr/bin/systemctl",
				"systemd-run": "/usr/bin/systemd-run",
			},
			runSystemctlFn: func(_ context.Context, _ string, args ...string) ([]byte, error) {
				if slices.Contains(args, "show") {
					return []byte("LoadState=loaded\nUnitFileState=enabled\nActiveState=failed\n"), nil
				}
				return []byte("Job for persona-herdr.service failed: start-limit-hit\n"), errors.New("exit status 1")
			},
		}
		_, err := LaunchServerWith(context.Background(), "/opt/bin/herdr", "/tmp/herdr.sock", fake.ops())
		if err == nil {
			t.Fatal("expected error from systemctl start failure")
		}
		if !strings.Contains(err.Error(), ServiceUnit) || !strings.Contains(err.Error(), "start-limit-hit") {
			t.Fatalf("unexpected error: %v", err)
		}
		if starts := fake.starts(); len(starts) != 0 {
			t.Fatalf("must not fall back to systemd-run when managed unit fails: %+v", starts)
		}
	})

	t.Run("canceled context during probe does not fall back", func(t *testing.T) {
		setDefaultHerdrEnv(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		fake := &fakeHerdrLauncher{
			hasSystemdUser: true,
			bins: map[string]string{
				"systemctl":   "/usr/bin/systemctl",
				"systemd-run": "/usr/bin/systemd-run",
			},
			runSystemctlFn: func(ctx context.Context, _ string, _ ...string) ([]byte, error) {
				return nil, ctx.Err()
			},
		}
		_, err := LaunchServerWith(ctx, "/opt/bin/herdr", "/tmp/herdr.sock", fake.ops())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if starts := fake.starts(); len(starts) != 0 {
			t.Fatalf("must not fall back on canceled context: %+v", starts)
		}
	})
}

func TestLaunchServerWithFallbacks(t *testing.T) {
	t.Run("unit not-found falls back to systemd-run", func(t *testing.T) {
		setDefaultHerdrEnv(t)
		fake := &fakeHerdrLauncher{
			hasSystemdUser: true,
			bins: map[string]string{
				"systemctl":   "/usr/bin/systemctl",
				"systemd-run": "/usr/bin/systemd-run",
			},
			runSystemctlFn: func(_ context.Context, _ string, _ ...string) ([]byte, error) {
				return []byte("LoadState=not-found\nUnitFileState=\nActiveState=inactive\n"), nil
			},
		}
		exited, err := LaunchServerWith(context.Background(), "/opt/bin/herdr", "/tmp/herdr.sock", fake.ops())
		if err != nil || exited == nil {
			t.Fatalf("LaunchServerWith: exited=%v err=%v", exited, err)
		}
		starts := fake.starts()
		if len(starts) != 1 || !starts[0].viaSystemd {
			t.Fatalf("starts = %+v, want 1 viaSystemd start", starts)
		}
		wantPrefix := []string{"/usr/bin/systemd-run", "--user", "--quiet", "--collect", "--unit=" + Unit}
		if len(starts[0].argv) < len(wantPrefix) || !slices.Equal(starts[0].argv[:len(wantPrefix)], wantPrefix) {
			t.Fatalf("argv = %q, want prefix %q", starts[0].argv, wantPrefix)
		}
	})

	t.Run("disabled inactive unit falls back to systemd-run", func(t *testing.T) {
		setDefaultHerdrEnv(t)
		fake := &fakeHerdrLauncher{
			hasSystemdUser: true,
			bins: map[string]string{
				"systemctl":   "/usr/bin/systemctl",
				"systemd-run": "/usr/bin/systemd-run",
			},
			runSystemctlFn: func(_ context.Context, _ string, _ ...string) ([]byte, error) {
				return []byte("LoadState=loaded\nUnitFileState=disabled\nActiveState=inactive\n"), nil
			},
		}
		if _, err := LaunchServerWith(context.Background(), "/opt/bin/herdr", "/tmp/herdr.sock", fake.ops()); err != nil {
			t.Fatalf("LaunchServerWith: %v", err)
		}
		starts := fake.starts()
		if len(starts) != 1 || !starts[0].viaSystemd || starts[0].argv[0] != "/usr/bin/systemd-run" {
			t.Fatalf("starts = %+v, want systemd-run fallback", starts)
		}
	})

	t.Run("systemctl show error falls back to systemd-run", func(t *testing.T) {
		setDefaultHerdrEnv(t)
		fake := &fakeHerdrLauncher{
			hasSystemdUser: true,
			bins: map[string]string{
				"systemctl":   "/usr/bin/systemctl",
				"systemd-run": "/usr/bin/systemd-run",
			},
			runSystemctlFn: func(_ context.Context, _ string, _ ...string) ([]byte, error) {
				return []byte("Failed to connect to bus\n"), errors.New("exit status 1")
			},
		}
		if _, err := LaunchServerWith(context.Background(), "/opt/bin/herdr", "/tmp/herdr.sock", fake.ops()); err != nil {
			t.Fatalf("LaunchServerWith: %v", err)
		}
		starts := fake.starts()
		if len(starts) != 1 || !starts[0].viaSystemd {
			t.Fatalf("starts = %+v, want systemd-run fallback", starts)
		}
	})

	t.Run("no systemd user manager falls back to direct launch", func(t *testing.T) {
		setDefaultHerdrEnv(t)
		fake := &fakeHerdrLauncher{
			hasSystemdUser: false,
			bins: map[string]string{
				"systemctl":   "/usr/bin/systemctl",
				"systemd-run": "/usr/bin/systemd-run",
			},
		}
		if _, err := LaunchServerWith(context.Background(), "/opt/bin/herdr", "/tmp/herdr.sock", fake.ops()); err != nil {
			t.Fatalf("LaunchServerWith: %v", err)
		}
		if calls := fake.calls(); len(calls) != 0 {
			t.Fatalf("systemctl called without systemd user manager: %+v", calls)
		}
		starts := fake.starts()
		if len(starts) != 1 || starts[0].viaSystemd || starts[0].argv[0] != "/usr/bin/env" {
			t.Fatalf("starts = %+v, want direct /usr/bin/env launch", starts)
		}
	})

	t.Run("no systemctl or systemd-run falls back to direct launch", func(t *testing.T) {
		setDefaultHerdrEnv(t)
		fake := &fakeHerdrLauncher{
			hasSystemdUser: true,
			bins:           map[string]string{},
		}
		if _, err := LaunchServerWith(context.Background(), "/opt/bin/herdr", "/tmp/herdr.sock", fake.ops()); err != nil {
			t.Fatalf("LaunchServerWith: %v", err)
		}
		starts := fake.starts()
		if len(starts) != 1 || starts[0].viaSystemd || starts[0].argv[0] != "/usr/bin/env" {
			t.Fatalf("starts = %+v, want direct launch", starts)
		}
	})

	t.Run("custom HERDR_SESSION bypasses default systemd service", func(t *testing.T) {
		setDefaultHerdrEnv(t)
		t.Setenv("HERDR_SESSION", "custom-ws")
		fake := &fakeHerdrLauncher{
			hasSystemdUser: true,
			bins: map[string]string{
				"systemctl":   "/usr/bin/systemctl",
				"systemd-run": "/usr/bin/systemd-run",
			},
		}
		if _, err := LaunchServerWith(context.Background(), "/opt/bin/herdr", "/tmp/herdr.sock", fake.ops()); err != nil {
			t.Fatalf("LaunchServerWith: %v", err)
		}
		if calls := fake.calls(); len(calls) != 0 {
			t.Fatalf("default systemd service queried for custom session: %+v", calls)
		}
		starts := fake.starts()
		if len(starts) != 1 || !starts[0].viaSystemd || !slices.Contains(starts[0].argv, "--unit="+UnitOf("custom-ws")) {
			t.Fatalf("starts = %+v, want transient unit for custom session", starts)
		}
	})

	t.Run("explicit HERDR_SOCKET_PATH bypasses default systemd service", func(t *testing.T) {
		setDefaultHerdrEnv(t)
		t.Setenv("HERDR_SOCKET_PATH", "/tmp/custom-herdr.sock")
		fake := &fakeHerdrLauncher{
			hasSystemdUser: true,
			bins: map[string]string{
				"systemctl":   "/usr/bin/systemctl",
				"systemd-run": "/usr/bin/systemd-run",
			},
		}
		if _, err := LaunchServerWith(context.Background(), "/opt/bin/herdr", "/tmp/custom-herdr.sock", fake.ops()); err != nil {
			t.Fatalf("LaunchServerWith: %v", err)
		}
		if calls := fake.calls(); len(calls) != 0 {
			t.Fatalf("default systemd service queried with explicit HERDR_SOCKET_PATH: %+v", calls)
		}
		starts := fake.starts()
		if len(starts) != 1 || !starts[0].viaSystemd {
			t.Fatalf("starts = %+v, want systemd-run fallback", starts)
		}
	})
}

// The transient herdr unit keeps running when one of its panes is OOM-killed, where systemd can be told so (#18675).
func TestLaunchServerWithTransientUnitOOMPolicy(t *testing.T) {
	for version, want := range map[int]bool{255: true, 243: true, 242: false} {
		setDefaultHerdrEnv(t)
		fake := &fakeHerdrLauncher{
			hasSystemdUser: true,
			version:        version,
			bins:           map[string]string{"systemd-run": "/usr/bin/systemd-run"},
		}
		if _, err := LaunchServerWith(context.Background(), "/opt/bin/herdr", "/tmp/herdr.sock", fake.ops()); err != nil {
			t.Fatalf("systemd %d: %v", version, err)
		}
		starts := fake.starts()
		if len(starts) != 1 || !starts[0].viaSystemd {
			t.Fatalf("systemd %d: starts = %+v", version, starts)
		}
		argv := starts[0].argv
		wantPrefix := []string{"/usr/bin/systemd-run", "--user", "--quiet", "--collect", "--unit=" + Unit}
		if want {
			wantPrefix = append(wantPrefix, "-p", "OOMPolicy=continue")
		}
		if len(argv) < len(wantPrefix) || !slices.Equal(argv[:len(wantPrefix)], wantPrefix) || !want && slices.Contains(argv, "OOMPolicy=continue") {
			t.Fatalf("systemd %d: argv = %q, want prefix %q", version, argv, wantPrefix)
		}
	}
}

// TestRapidSystemdUnitStateClassification drives ParseSystemdUnitState with
// random show output and checks the managed/active predicates against the
// explicit state model.
func TestRapidSystemdUnitStateClassification(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		activeStates := []string{"active", "activating", "reloading", "refreshing", "inactive", "failed"}
		unitStates := []string{"enabled", "enabled-runtime", "static", "alias", "indirect", "generated", "disabled", "masked"}
		loadStates := []string{"loaded", "not-found", "bad-setting", "error"}

		as := activeStates[rapid.IntRange(0, len(activeStates)-1).Draw(t, "active")]
		us := unitStates[rapid.IntRange(0, len(unitStates)-1).Draw(t, "unitfile")]
		ls := loadStates[rapid.IntRange(0, len(loadStates)-1).Draw(t, "load")]

		var b strings.Builder
		b.WriteString("LoadState=" + ls + "\n")
		b.WriteString("UnitFileState=" + us + "\n")
		b.WriteString("ActiveState=" + as + "\n")
		// A garbage line must be ignored.
		b.WriteString("GarbageLineWithoutEquals\n")

		st, seen := ParseSystemdUnitState(b.String())
		if !seen {
			t.Fatalf("expected seen=true for well-formed fields")
		}
		if st.loadState != ls || st.unitFileState != us || st.activeState != as {
			t.Fatalf("parsed state mismatch: %+v", st)
		}
		wantActive := as == "active" || as == "activating" || as == "reloading" || as == "refreshing"
		if st.ActiveOrStarting() != wantActive {
			t.Fatalf("ActiveOrStarting=%v want %v for %s", st.ActiveOrStarting(), wantActive, as)
		}
		wantManaged := ls == "loaded" && (wantActive ||
			us == "enabled" || us == "enabled-runtime" || us == "static" ||
			us == "alias" || us == "indirect" || us == "generated")
		if st.Managed() != wantManaged {
			t.Fatalf("Managed=%v want %v (load=%s active=%s unit=%s)", st.Managed(), wantManaged, ls, as, us)
		}
	})
}
