package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNodeProbesHookBeforeKeepingSettings(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{name: "runs", body: `test "$1" = hook && ! read -r line`},
		{name: "killed", body: "kill -KILL $$", want: "signal: killed"},
		{name: "crashes", body: "exit 7", want: "exit status 7"},
		{name: "missing", want: "no such file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newAgyTestEnv(t, "")
			bin := filepath.Join(t.TempDir(), "hook with spaces")
			if tc.body != "" {
				writeHookExecutable(t, bin, tc.body)
			}
			claude, agy := filepath.Join(e.claude, "settings.json"), agyHooksPath(e.gemini)
			userHook := `{"type":"command","command":"user-guard"}`
			group := `{"matcher":".*","hooks":[` + userHook + `]}`
			claudeSettings := `{"hooks":{"PermissionRequest":[` + group + `]}}`
			agySettings := `{"agent-bypass-allow":{"PreToolUse":[` + group + `],"Stop":[` + group + `]},"other":{"PreToolUse":[` + group + `]}}`
			// 保留混在同一个 matcher 中的用户钩子，同时识别新旧两个所有权标记。
			owned := `{"type":"command","command":"old-hook ` + renamedTagFlag + `"},`
			writeJSON(t, claude, strings.Replace(claudeSettings, userHook, owned+userHook, 1))
			writeJSON(t, agy, strings.Replace(agySettings, userHook, strings.Replace(owned, renamedTagFlag, tagFlag, 1)+userHook, 1))
			n, ctx := startProbeTestNode(t, e, bin)
			dirs := probeTestStatus(t, n, ctx)
			if len(dirs) != 2 {
				t.Fatalf("dirs: %+v", dirs)
			}
			for _, dir := range dirs {
				if dir.Installed != (tc.want == "") || !strings.Contains(dir.Error, tc.want) {
					t.Errorf("expected probe result %q: %+v", tc.want, dir)
				}
				if strings.Contains(dir.Error, bin) {
					t.Errorf("diagnostic leaked executable path: %s", dir.Error)
				}
			}
			if tc.want != "" {
				if hasHook(claude) || hasAgyHook(agy) {
					t.Fatal("broken executable remains registered")
				}
				assertHookSettings(t, claude, claudeSettings)
				assertHookSettings(t, agy, agySettings)
			}
		})
	}
}

func TestNodeStatusRemovesHookWhenExecutableStopsWorking(t *testing.T) {
	e := newAgyTestEnv(t, "")
	bin := filepath.Join(t.TempDir(), "hook")
	writeHookExecutable(t, bin, "exit 0")
	n, ctx := startProbeTestNode(t, e, bin)
	writeHookExecutable(t, bin, "kill -KILL $$")
	for _, dir := range probeTestStatus(t, n, ctx) {
		if dir.Installed || !strings.Contains(dir.Error, "signal: killed") {
			t.Errorf("status retained broken hook: %+v", dir)
		}
	}
	if hasHook(filepath.Join(e.claude, "settings.json")) || hasAgyHook(agyHooksPath(e.gemini)) {
		t.Fatal("status left a broken hook in settings")
	}
	if _, err := os.Stat(filepath.Join(e.data, heartbeatFile)); !os.IsNotExist(err) {
		t.Fatalf("heartbeat after failed probe: %v", err)
	}
}

func TestNodeRecoversHooksAfterProbeFailure(t *testing.T) {
	const shortTimeout = 200 * time.Millisecond
	for _, tc := range []struct {
		name      string
		body      string
		problem   string
		viaStatus bool
		timeout   time.Duration
	}{
		{name: "refresh/exit status", body: "exit 7", problem: "exit status 7"},
		{name: "status/killed", body: "kill -KILL $$", problem: "signal: killed", viaStatus: true},
		{name: "refresh/timeout", body: "exec /bin/sleep 6", problem: "timed out", timeout: shortTimeout},
		{name: "status/timeout", body: "exec /bin/sleep 6", problem: "timed out", viaStatus: true, timeout: shortTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newAgyTestEnv(t, "")
			bin := workingHookExecutable(t)
			n, ctx := startProbeTestNode(t, e, bin)
			claude, agy := filepath.Join(e.claude, "settings.json"), agyHooksPath(e.gemini)
			heartbeat := filepath.Join(e.data, heartbeatFile)
			reconcile := func() []dirState {
				if tc.viaStatus {
					return probeTestStatus(t, n, ctx)
				}
				n.refresh(ctx)
				n.mu.Lock()
				defer n.mu.Unlock()
				return n.check()
			}
			assertState := func(dirs []dirState, wantProblem string) {
				t.Helper()
				wantInstalled := wantProblem == ""
				if len(dirs) != 2 {
					t.Fatalf("want both directories in status, got %d", len(dirs))
				}
				for _, dir := range dirs {
					if dir.Installed != wantInstalled || dir.Error != wantProblem {
						t.Fatalf("%s: want installed=%t and error %q, got installed=%t and error %q", dir.Dir, wantInstalled, wantProblem, dir.Installed, dir.Error)
					}
				}
				claudeInstalled, agyInstalled := hasHook(claude), hasAgyHook(agy)
				if claudeInstalled != wantInstalled || agyInstalled != wantInstalled {
					t.Fatalf("want both settings entries installed=%t, got Claude=%t Antigravity=%t", wantInstalled, claudeInstalled, agyInstalled)
				}
				if wantInstalled {
					if !alive(heartbeat, time.Now()) {
						t.Fatal("no fresh heartbeat with healthy hooks")
					}
				} else if _, err := os.Stat(heartbeat); !os.IsNotExist(err) {
					t.Fatalf("heartbeat after failed probe: %v", err)
				}
			}

			assertState(probeTestStatus(t, n, ctx), "")
			writeHookExecutable(t, bin, tc.body)
			n.mu.Lock()
			n.probeTimeout = tc.timeout
			n.mu.Unlock()
			assertState(reconcile(), hookProbeFailed+": "+tc.problem)
			writeHookExecutable(t, bin, "exit 0")
			n.mu.Lock()
			n.probeTimeout = 0
			n.mu.Unlock()
			assertState(reconcile(), "")
		})
	}
}

func TestNodeRefreshDisablesBrokenHookWithoutFollowingProfileSymlink(t *testing.T) {
	root := t.TempDir()
	personaHome := filepath.Join(root, "state", "persona")
	profiles := filepath.Join(personaHome, "profiles")
	profile := filepath.Join(profiles, "channel")
	if err := os.MkdirAll(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	n, data, _ := profileCleanupNode(t, personaHome, []string{"~/.claude"})
	settings := filepath.Join(profile, "settings.json")
	if !hasHook(settings) {
		t.Fatal("automatic profile hook was not installed")
	}
	outside := filepath.Join(root, "outside.json")
	if err := os.Rename(settings, outside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, settings); err != nil {
		t.Fatal(err)
	}
	newProfile := filepath.Join(profiles, "new-channel")
	if err := os.MkdirAll(newProfile, 0o700); err != nil {
		t.Fatal(err)
	}
	seeded := filepath.Join(newProfile, "settings.json")
	if _, err := installHookWith(seeded, n.matcher, hookCommand(n.bin, newProfile, data)); err != nil {
		t.Fatal(err)
	}

	writeHookExecutable(t, n.bin, "exit 7")
	n.refresh(t.Context())
	if !hasHook(outside) {
		t.Fatal("probe cleanup followed an automatic profile's settings symlink")
	}
	if hasHook(seeded) || hasHook(filepath.Join(root, "home", "me", ".claude", "settings.json")) {
		t.Fatal("refresh left a broken hook registered")
	}
	if _, err := os.Stat(filepath.Join(data, heartbeatFile)); !os.IsNotExist(err) {
		t.Fatalf("heartbeat after failed refresh: %v", err)
	}
}

func writeHookExecutable(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func workingHookExecutable(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hook")
	writeHookExecutable(t, path, "exit 0")
	return path
}

func startProbeTestNode(t *testing.T, e agyTestEnv, bin string) (*node, context.Context) {
	t.Helper()
	n := &node{bin: bin}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() {
		cancel()
		n.cleanup()
	})
	if _, err := n.init(ctx, initWith(env{data: e.data}, `{}`), nil); err != nil {
		t.Fatalf("hook probe must be nonfatal: %v", err)
	}
	return n, ctx
}

func probeTestStatus(t *testing.T, n *node, ctx context.Context) []dirState {
	t.Helper()
	raw, err := n.program(currentExtensionID, "test").Namespaces["bypass"](ctx, "status", nil)
	if err != nil {
		t.Fatal(err)
	}
	return raw.(status).Dirs
}

func assertHookSettings(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !sameJSON(got, []byte(want)) {
		t.Fatalf("user hooks changed in %s:\n%s", path, got)
	}
}
