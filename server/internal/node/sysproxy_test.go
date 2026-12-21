package node

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/netdiag"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

func envMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	return m
}

func unsetEnv(t *testing.T, keys ...string) {
	t.Helper()
	type saved struct {
		val string
		ok  bool
	}
	prev := make(map[string]saved, len(keys))
	for _, k := range keys {
		v, ok := os.LookupEnv(k)
		prev[k] = saved{val: v, ok: ok}
		if err := os.Unsetenv(k); err != nil {
			t.Fatalf("Unsetenv(%s): %v", k, err)
		}
	}
	t.Cleanup(func() {
		for _, k := range keys {
			s := prev[k]
			if s.ok {
				_ = os.Setenv(k, s.val)
			} else {
				_ = os.Unsetenv(k)
			}
		}
	})
}

func TestWithSystemProxyEnvRespectsExplicitEnv(t *testing.T) {
	oldDetect, oldShell := detectSystemProxy, detectShellProxy
	t.Cleanup(func() { detectSystemProxy, detectShellProxy = oldDetect, oldShell })
	detectShellProxy = func(context.Context) shellProxy {
		t.Error("detectShellProxy should not be called when explicit or system proxy applies")
		return shellProxy{}
	}

	for _, key := range netdiag.ProxyVars {
		t.Run(key+" non-empty", func(t *testing.T) {
			called := false
			detectSystemProxy = func(context.Context) systemProxy {
				called = true
				return systemProxy{
					HTTP:  "http://127.0.0.1:7890",
					HTTPS: "http://127.0.0.1:7890",
					SOCKS: "socks5h://127.0.0.1:7890",
				}
			}
			base := []string{"PATH=/usr/bin", key + "=http://proxy.example.com:8888"}
			got := withSystemProxyEnv(context.Background(), base)
			if called {
				t.Fatalf("detectSystemProxy was called despite explicit %s", key)
			}
			if !slices.Equal(got, base) {
				t.Fatalf("env changed despite explicit %s: got %v, want %v", key, got, base)
			}
		})

		t.Run(key+" explicit empty disables fallback", func(t *testing.T) {
			called := false
			detectSystemProxy = func(context.Context) systemProxy {
				called = true
				return systemProxy{
					HTTP:  "http://127.0.0.1:7890",
					HTTPS: "http://127.0.0.1:7890",
					SOCKS: "socks5h://127.0.0.1:7890",
				}
			}
			base := []string{"PATH=/usr/bin", key + "="}
			got := withSystemProxyEnv(context.Background(), base)
			if called {
				t.Fatalf("detectSystemProxy was called despite explicit empty %s=", key)
			}
			if !slices.Equal(got, base) {
				t.Fatalf("env changed despite explicit empty %s=: got %v, want %v", key, got, base)
			}
		})
	}

	t.Run("unset proxy vars falls back to system proxy", func(t *testing.T) {
		called := false
		detectSystemProxy = func(context.Context) systemProxy {
			called = true
			return systemProxy{HTTPS: "http://127.0.0.1:7890"}
		}
		base := []string{"PATH=/usr/bin"}
		got := withSystemProxyEnv(context.Background(), base)
		if !called {
			t.Fatal("detectSystemProxy was not called when proxy vars were unset")
		}
		m := envMap(got)
		if m["HTTPS_PROXY"] != "http://127.0.0.1:7890" || m["https_proxy"] != "http://127.0.0.1:7890" {
			t.Fatalf("system proxy not injected: %v", m)
		}
	})
}

func TestAgyBridgeEnvSystemProxyIntegration(t *testing.T) {
	oldDetect, oldShell := detectSystemProxy, detectShellProxy
	t.Cleanup(func() { detectSystemProxy, detectShellProxy = oldDetect, oldShell })
	detectShellProxy = func(context.Context) shellProxy {
		t.Error("detectShellProxy should not be called when explicit or system proxy applies")
		return shellProxy{}
	}

	detected := systemProxy{
		HTTP:                   "http://127.0.0.1:7890",
		HTTPS:                  "http://127.0.0.1:7890",
		SOCKS:                  "socks5h://127.0.0.1:7890",
		Exceptions:             []string{"192.0.2.0/24", ".local"},
		ExcludeSimpleHostnames: true,
	}

	t.Run("injects system proxy when launchd env has no proxy", func(t *testing.T) {
		detectSystemProxy = func(context.Context) systemProxy { return detected }
		rh := testRuntimeHost(t, "test", "/tmp/persona-runtime.sock")
		got := agyBridgeEnv(context.Background(), rh, []string{"PATH=/usr/bin"})
		m := envMap(got)
		if m["PERSONA_RUNTIME_SOCKET"] != "/tmp/persona-runtime.sock" {
			t.Fatalf("PERSONA_RUNTIME_SOCKET = %q", m["PERSONA_RUNTIME_SOCKET"])
		}
		if m["HTTPS_PROXY"] != "http://127.0.0.1:7890" || m["https_proxy"] != "http://127.0.0.1:7890" {
			t.Fatalf("HTTPS proxy not injected: %v", m)
		}
		if m["ALL_PROXY"] != "socks5h://127.0.0.1:7890" || m["all_proxy"] != "socks5h://127.0.0.1:7890" {
			t.Fatalf("ALL proxy not injected: %v", m)
		}
		wantNoProxy := "localhost,127.0.0.1,::1,192.0.2.0/24,.local"
		if m["NO_PROXY"] != wantNoProxy || m["no_proxy"] != wantNoProxy {
			t.Fatalf("NO_PROXY=%q no_proxy=%q, want %q", m["NO_PROXY"], m["no_proxy"], wantNoProxy)
		}
	})

	t.Run("adds single-label gateway host to NO_PROXY when ExcludeSimpleHostnames is on", func(t *testing.T) {
		detectSystemProxy = func(context.Context) systemProxy { return detected }
		rh := testRuntimeHost(t, "test", "/tmp/persona-runtime.sock")
		got := agyBridgeEnv(context.Background(), rh, []string{"PATH=/usr/bin", "GOOGLE_GEMINI_BASE_URL=http://gateway"})
		m := envMap(got)
		wantNoProxy := "localhost,127.0.0.1,::1,192.0.2.0/24,.local,gateway"
		if m["NO_PROXY"] != wantNoProxy || m["no_proxy"] != wantNoProxy {
			t.Fatalf("NO_PROXY=%q no_proxy=%q, want %q", m["NO_PROXY"], m["no_proxy"], wantNoProxy)
		}
	})

	t.Run("merges existing NO_PROXY with loopback and system exceptions", func(t *testing.T) {
		detectSystemProxy = func(context.Context) systemProxy { return detected }
		rh := testRuntimeHost(t, "test", "/tmp/persona-runtime.sock")
		got := agyBridgeEnv(context.Background(), rh, []string{"PATH=/usr/bin", "NO_PROXY=gateway.example.com"})
		m := envMap(got)
		wantNoProxy := "gateway.example.com,localhost,127.0.0.1,::1,192.0.2.0/24,.local"
		if m["NO_PROXY"] != wantNoProxy || m["no_proxy"] != wantNoProxy {
			t.Fatalf("NO_PROXY=%q no_proxy=%q, want %q", m["NO_PROXY"], m["no_proxy"], wantNoProxy)
		}
	})

	t.Run("explicit proxy suppresses system proxy fallback", func(t *testing.T) {
		called := false
		detectSystemProxy = func(context.Context) systemProxy {
			called = true
			return detected
		}
		rh := testRuntimeHost(t, "test", "/tmp/persona-runtime.sock")
		got := agyBridgeEnv(context.Background(), rh, []string{"PATH=/usr/bin", "HTTPS_PROXY=http://proxy.example.com:3128"})
		if called {
			t.Fatal("detectSystemProxy should not be called when base explicitly sets HTTPS_PROXY")
		}
		m := envMap(got)
		if m["HTTPS_PROXY"] != "http://proxy.example.com:3128" {
			t.Fatalf("HTTPS_PROXY = %q", m["HTTPS_PROXY"])
		}
		if _, ok := m["ALL_PROXY"]; ok {
			t.Fatalf("unexpected ALL_PROXY injected alongside explicit proxy: %v", m)
		}
	})

	t.Run("explicit empty proxy disables system proxy fallback", func(t *testing.T) {
		called := false
		detectSystemProxy = func(context.Context) systemProxy {
			called = true
			return detected
		}
		rh := testRuntimeHost(t, "test", "/tmp/persona-runtime.sock")
		got := agyBridgeEnv(context.Background(), rh, []string{"PATH=/usr/bin", "HTTP_PROXY="})
		if called {
			t.Fatal("detectSystemProxy should not be called when base explicitly clears HTTP_PROXY")
		}
		m := envMap(got)
		if v, ok := m["HTTP_PROXY"]; !ok || v != "" {
			t.Fatalf("HTTP_PROXY = %q (ok=%v), want explicit empty", v, ok)
		}
		if _, ok := m["HTTPS_PROXY"]; ok {
			t.Fatalf("unexpected HTTPS_PROXY injected: %v", m)
		}
	})

	t.Run("process explicit empty proxy disables system proxy fallback", func(t *testing.T) {
		called := false
		detectSystemProxy = func(context.Context) systemProxy {
			called = true
			return detected
		}
		rh := testRuntimeHost(t, "test", "/tmp/persona-runtime.sock")
		got := agyBridgeEnv(context.Background(), rh, []string{"PATH=/usr/bin", "HTTPS_PROXY="})
		if called {
			t.Fatal("detectSystemProxy should not be called when process env explicitly sets HTTPS_PROXY=")
		}
		m := envMap(got)
		if v, ok := m["HTTPS_PROXY"]; !ok || v != "" {
			t.Fatalf("HTTPS_PROXY = %q (ok=%v), want explicit empty", v, ok)
		}
		if _, ok := m["HTTP_PROXY"]; ok {
			t.Fatalf("unexpected HTTP_PROXY injected: %v", m)
		}
	})
}

func TestAgyBridgeCommandInjectsSystemProxyEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	pkgRoot := filepath.Join(dir, "pkgs")
	companion := filepath.Join(pkgRoot, agyPackage, "antigravity", "companion.mjs")
	if err := os.MkdirAll(filepath.Dir(companion), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(companion, []byte("// test companion\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(runtimepkg.OverrideEnv, pkgRoot)

	fakeNode := filepath.Join(dir, "node")
	if err := os.WriteFile(fakeNode, []byte("#!/bin/sh\nprintf 22.14.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_NODEJS", fakeNode)

	oldDetect, oldShell := detectSystemProxy, detectShellProxy
	t.Cleanup(func() { detectSystemProxy, detectShellProxy = oldDetect, oldShell })
	detectShellProxy = func(context.Context) shellProxy {
		t.Error("detectShellProxy should not be called when explicit or system proxy applies")
		return shellProxy{}
	}

	allProxyAndBypass := append(slices.Clone(netdiag.ProxyVars), "NO_PROXY", "no_proxy")

	t.Run("inherits system proxy when proxy env vars are unset", func(t *testing.T) {
		detectSystemProxy = func(context.Context) systemProxy {
			return systemProxy{
				HTTP:       "http://127.0.0.1:7890",
				HTTPS:      "http://127.0.0.1:7890",
				SOCKS:      "socks5h://127.0.0.1:7890",
				Exceptions: []string{".local"},
			}
		}
		unsetEnv(t, allProxyAndBypass...)

		rh := testRuntimeHost(t, "test", filepath.Join(dir, "runtime.sock"))
		cmd, err := agyBridgeCommand(context.Background(), rh, "/opt/bin/agy", "builtin-test")
		if err != nil {
			t.Fatalf("agyBridgeCommand: %v", err)
		}
		m := envMap(cmd.Env)
		if m["PERSONA_RUNTIME_SOCKET"] != rh.path {
			t.Fatalf("PERSONA_RUNTIME_SOCKET = %q, want %q", m["PERSONA_RUNTIME_SOCKET"], rh.path)
		}
		if m["HTTP_PROXY"] != "http://127.0.0.1:7890" || m["http_proxy"] != "http://127.0.0.1:7890" {
			t.Fatalf("HTTP proxy missing from cmd.Env: HTTP_PROXY=%q http_proxy=%q", m["HTTP_PROXY"], m["http_proxy"])
		}
		if m["HTTPS_PROXY"] != "http://127.0.0.1:7890" || m["https_proxy"] != "http://127.0.0.1:7890" {
			t.Fatalf("HTTPS proxy missing from cmd.Env: HTTPS_PROXY=%q https_proxy=%q", m["HTTPS_PROXY"], m["https_proxy"])
		}
		if m["ALL_PROXY"] != "socks5h://127.0.0.1:7890" || m["all_proxy"] != "socks5h://127.0.0.1:7890" {
			t.Fatalf("ALL proxy missing from cmd.Env: ALL_PROXY=%q all_proxy=%q", m["ALL_PROXY"], m["all_proxy"])
		}
		wantNoProxy := "localhost,127.0.0.1,::1,.local"
		if m["NO_PROXY"] != wantNoProxy || m["no_proxy"] != wantNoProxy {
			t.Fatalf("NO_PROXY=%q no_proxy=%q, want %q", m["NO_PROXY"], m["no_proxy"], wantNoProxy)
		}
	})

	t.Run("explicit empty HTTPS_PROXY= in process env suppresses system proxy fallback", func(t *testing.T) {
		called := false
		detectSystemProxy = func(context.Context) systemProxy {
			called = true
			return systemProxy{HTTP: "http://127.0.0.1:7890", HTTPS: "http://127.0.0.1:7890"}
		}
		unsetEnv(t, allProxyAndBypass...)
		t.Setenv("HTTPS_PROXY", "")

		rh := testRuntimeHost(t, "test", filepath.Join(dir, "runtime.sock"))
		cmd, err := agyBridgeCommand(context.Background(), rh, "/opt/bin/agy", "builtin-test")
		if err != nil {
			t.Fatalf("agyBridgeCommand: %v", err)
		}
		if called {
			t.Fatal("detectSystemProxy should not be called when HTTPS_PROXY= is explicitly set")
		}
		m := envMap(cmd.Env)
		if v, ok := m["HTTPS_PROXY"]; !ok || v != "" {
			t.Fatalf("HTTPS_PROXY = %q (ok=%v), want explicit empty", v, ok)
		}
		if _, ok := m["HTTP_PROXY"]; ok {
			t.Fatalf("unexpected HTTP_PROXY=%q when HTTPS_PROXY= was explicitly set", m["HTTP_PROXY"])
		}
	})

	t.Run("preserves explicit process proxy without probing system proxy", func(t *testing.T) {
		called := false
		detectSystemProxy = func(context.Context) systemProxy {
			called = true
			return systemProxy{HTTP: "http://127.0.0.1:7890", HTTPS: "http://127.0.0.1:7890"}
		}
		unsetEnv(t, allProxyAndBypass...)
		t.Setenv("HTTPS_PROXY", "http://proxy.example.com:8888")

		rh := testRuntimeHost(t, "test", filepath.Join(dir, "runtime.sock"))
		cmd, err := agyBridgeCommand(context.Background(), rh, "/opt/bin/agy", "builtin-test")
		if err != nil {
			t.Fatalf("agyBridgeCommand: %v", err)
		}
		if called {
			t.Fatal("detectSystemProxy should not be called when HTTPS_PROXY is explicitly set")
		}
		m := envMap(cmd.Env)
		if m["HTTPS_PROXY"] != "http://proxy.example.com:8888" {
			t.Fatalf("HTTPS_PROXY = %q, want http://proxy.example.com:8888", m["HTTPS_PROXY"])
		}
		if _, ok := m["HTTP_PROXY"]; ok {
			t.Fatalf("unexpected HTTP_PROXY=%q when explicit HTTPS_PROXY was set", m["HTTP_PROXY"])
		}
	})
}

func TestReadSystemProxyCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := readSystemProxy(ctx); got.HasProxy() || len(got.Exceptions) != 0 {
		t.Fatalf("readSystemProxy(canceled) = %+v, want empty", got)
	}
}

func TestWithShellProxyEnvRespectsExplicitEnv(t *testing.T) {
	oldShell := detectShellProxy
	t.Cleanup(func() { detectShellProxy = oldShell })

	for _, key := range netdiag.ProxyVars {
		t.Run(key+" non-empty", func(t *testing.T) {
			called := false
			detectShellProxy = func(context.Context) shellProxy {
				called = true
				return shellProxy{HTTPSProxy: "http://127.0.0.1:7890"}
			}
			base := []string{"PATH=/usr/bin", key + "=http://proxy.example.com:8888"}
			got := withShellProxyEnv(context.Background(), base)
			if called {
				t.Fatalf("detectShellProxy was called despite explicit %s", key)
			}
			if !slices.Equal(got, base) {
				t.Fatalf("env changed despite explicit %s: got %v, want %v", key, got, base)
			}
		})

		t.Run(key+" explicit empty disables fallback", func(t *testing.T) {
			called := false
			detectShellProxy = func(context.Context) shellProxy {
				called = true
				return shellProxy{HTTPSProxy: "http://127.0.0.1:7890"}
			}
			base := []string{"PATH=/usr/bin", key + "="}
			got := withShellProxyEnv(context.Background(), base)
			if called {
				t.Fatalf("detectShellProxy was called despite explicit empty %s=", key)
			}
			if !slices.Equal(got, base) {
				t.Fatalf("env changed despite explicit empty %s=: got %v, want %v", key, got, base)
			}
		})
	}
}

func TestAgyBridgeEnvProxyPrecedence(t *testing.T) {
	oldSys, oldShell := detectSystemProxy, detectShellProxy
	t.Cleanup(func() {
		detectSystemProxy, detectShellProxy = oldSys, oldShell
	})

	sysProxy := systemProxy{HTTPS: "http://127.0.0.1:7890"}
	shProxy := shellProxy{
		HTTPProxyLower:  "http://127.0.0.1:9990",
		HTTPSProxyLower: "http://127.0.0.1:9990",
		ALLProxyLower:   "socks5://127.0.0.1:9991",
		NoProxy:         ".corp.example.com",
	}

	t.Run("explicit process env beats system and shell without probing either", func(t *testing.T) {
		sysCalled, shellCalled := false, false
		detectSystemProxy = func(context.Context) systemProxy { sysCalled = true; return sysProxy }
		detectShellProxy = func(context.Context) shellProxy { shellCalled = true; return shProxy }

		rh := testRuntimeHost(t, "test", "/tmp/persona-runtime.sock")
		got := agyBridgeEnv(context.Background(), rh, []string{"PATH=/usr/bin", "HTTPS_PROXY=http://explicit.example.com:3128"})
		if sysCalled || shellCalled {
			t.Fatalf("unexpected fallback probe: sys=%v shell=%v", sysCalled, shellCalled)
		}
		m := envMap(got)
		if m["HTTPS_PROXY"] != "http://explicit.example.com:3128" {
			t.Fatalf("HTTPS_PROXY = %q", m["HTTPS_PROXY"])
		}
		if _, ok := m["ALL_PROXY"]; ok {
			t.Fatalf("unexpected ALL_PROXY injected: %v", m)
		}
	})

	t.Run("explicit empty process proxy disables both system and shell fallback", func(t *testing.T) {
		sysCalled, shellCalled := false, false
		detectSystemProxy = func(context.Context) systemProxy { sysCalled = true; return sysProxy }
		detectShellProxy = func(context.Context) shellProxy { shellCalled = true; return shProxy }

		rh := testRuntimeHost(t, "test", "/tmp/persona-runtime.sock")
		got := agyBridgeEnv(context.Background(), rh, []string{"PATH=/usr/bin", "HTTPS_PROXY="})
		if sysCalled || shellCalled {
			t.Fatalf("unexpected fallback probe: sys=%v shell=%v", sysCalled, shellCalled)
		}
		m := envMap(got)
		if v, ok := m["HTTPS_PROXY"]; !ok || v != "" {
			t.Fatalf("HTTPS_PROXY = %q (ok=%v), want explicit empty", v, ok)
		}
	})

	t.Run("explicit proxy and explicit empty proxy disable both system and shell fallback", func(t *testing.T) {
		for _, kv := range []string{"HTTPS_PROXY=http://provider.example.com:3128", "HTTP_PROXY="} {
			sysCalled, shellCalled := false, false
			detectSystemProxy = func(context.Context) systemProxy { sysCalled = true; return sysProxy }
			detectShellProxy = func(context.Context) shellProxy { shellCalled = true; return shProxy }

			rh := testRuntimeHost(t, "test", "/tmp/persona-runtime.sock")
			got := agyBridgeEnv(context.Background(), rh, []string{"PATH=/usr/bin", kv})
			if sysCalled || shellCalled {
				t.Fatalf("base %q triggered fallback probe: sys=%v shell=%v", kv, sysCalled, shellCalled)
			}
			k, want, _ := strings.Cut(kv, "=")
			m := envMap(got)
			if v, ok := m[k]; !ok || v != want {
				t.Fatalf("base %q: %s = %q (ok=%v), want %q", kv, k, v, ok, want)
			}
			if _, ok := m["ALL_PROXY"]; ok {
				t.Fatalf("base %q leaked shell ALL_PROXY: %v", kv, m)
			}
		}
	})

	t.Run("system proxy beats login shell without probing login shell", func(t *testing.T) {
		sysCalled, shellCalled := false, false
		detectSystemProxy = func(context.Context) systemProxy { sysCalled = true; return sysProxy }
		detectShellProxy = func(context.Context) shellProxy { shellCalled = true; return shProxy }

		rh := testRuntimeHost(t, "test", "/tmp/persona-runtime.sock")
		got := agyBridgeEnv(context.Background(), rh, []string{"PATH=/usr/bin"})
		if !sysCalled {
			t.Fatal("detectSystemProxy was not called")
		}
		if shellCalled {
			t.Fatal("detectShellProxy should not be called when system proxy is active")
		}
		m := envMap(got)
		if m["HTTPS_PROXY"] != "http://127.0.0.1:7890" || m["https_proxy"] != "http://127.0.0.1:7890" {
			t.Fatalf("system proxy did not win: %v", m)
		}
		if _, ok := m["ALL_PROXY"]; ok {
			t.Fatalf("shell ALL_PROXY leaked despite system proxy: %v", m)
		}
	})

	t.Run("falls back to login shell when process and system proxy are absent", func(t *testing.T) {
		sysCalled, shellCalled := false, false
		detectSystemProxy = func(context.Context) systemProxy { sysCalled = true; return systemProxy{} }
		detectShellProxy = func(context.Context) shellProxy { shellCalled = true; return shProxy }

		rh := testRuntimeHost(t, "test", "/tmp/persona-runtime.sock")
		got := agyBridgeEnv(context.Background(), rh, []string{"PATH=/usr/bin", "NO_PROXY=gateway.example.com"})
		if !sysCalled || !shellCalled {
			t.Fatalf("expected both probes in order: sys=%v shell=%v", sysCalled, shellCalled)
		}
		m := envMap(got)
		if m["PERSONA_RUNTIME_SOCKET"] != "/tmp/persona-runtime.sock" {
			t.Fatalf("bridge socket env missing: %v", m)
		}
		if m["HTTP_PROXY"] != "http://127.0.0.1:9990" || m["http_proxy"] != "http://127.0.0.1:9990" {
			t.Fatalf("HTTP proxy missing: %v", m)
		}
		if m["HTTPS_PROXY"] != "http://127.0.0.1:9990" || m["https_proxy"] != "http://127.0.0.1:9990" {
			t.Fatalf("HTTPS proxy missing: %v", m)
		}
		if m["ALL_PROXY"] != "socks5://127.0.0.1:9991" || m["all_proxy"] != "socks5://127.0.0.1:9991" {
			t.Fatalf("ALL proxy missing: %v", m)
		}
		wantNoProxy := "gateway.example.com,localhost,127.0.0.1,::1,.corp.example.com"
		if m["NO_PROXY"] != wantNoProxy || m["no_proxy"] != wantNoProxy {
			t.Fatalf("NO_PROXY=%q no_proxy=%q, want %q", m["NO_PROXY"], m["no_proxy"], wantNoProxy)
		}
	})

	t.Run("no proxy in process system or shell leaves env untouched", func(t *testing.T) {
		detectSystemProxy = func(context.Context) systemProxy { return systemProxy{} }
		detectShellProxy = func(context.Context) shellProxy { return shellProxy{} }

		rh := testRuntimeHost(t, "test", "/tmp/persona-runtime.sock")
		got := agyBridgeEnv(context.Background(), rh, []string{"PATH=/usr/bin"})
		m := envMap(got)
		for _, k := range append(slices.Clone(netdiag.ProxyVars), "NO_PROXY", "no_proxy") {
			if _, ok := m[k]; ok {
				t.Fatalf("unexpected %s=%q when no proxy is configured anywhere", k, m[k])
			}
		}
	})
}

func TestAgyBridgeCommandFallsBackToShellProxyEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	pkgRoot := filepath.Join(dir, "pkgs")
	companion := filepath.Join(pkgRoot, agyPackage, "antigravity", "companion.mjs")
	if err := os.MkdirAll(filepath.Dir(companion), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(companion, []byte("// test companion\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(runtimepkg.OverrideEnv, pkgRoot)

	fakeNode := filepath.Join(dir, "node")
	if err := os.WriteFile(fakeNode, []byte("#!/bin/sh\nprintf 22.14.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_NODEJS", fakeNode)

	oldSys, oldShell := detectSystemProxy, detectShellProxy
	t.Cleanup(func() { detectSystemProxy, detectShellProxy = oldSys, oldShell })
	detectSystemProxy = func(context.Context) systemProxy { return systemProxy{} }
	detectShellProxy = func(context.Context) shellProxy {
		return shellProxy{
			HTTPSProxyLower: "http://127.0.0.1:7890",
			NoProxy:         ".corp.local",
		}
	}

	unsetEnv(t, append(slices.Clone(netdiag.ProxyVars), "NO_PROXY", "no_proxy")...)
	rh := testRuntimeHost(t, "test", filepath.Join(dir, "runtime.sock"))
	cmd, err := agyBridgeCommand(context.Background(), rh, "/opt/bin/agy", "builtin-test")
	if err != nil {
		t.Fatalf("agyBridgeCommand: %v", err)
	}
	m := envMap(cmd.Env)
	if m["HTTPS_PROXY"] != "http://127.0.0.1:7890" || m["https_proxy"] != "http://127.0.0.1:7890" {
		t.Fatalf("shell HTTPS proxy missing from cmd.Env: HTTPS_PROXY=%q https_proxy=%q", m["HTTPS_PROXY"], m["https_proxy"])
	}
	wantNoProxy := "localhost,127.0.0.1,::1,.corp.local"
	if m["NO_PROXY"] != wantNoProxy || m["no_proxy"] != wantNoProxy {
		t.Fatalf("NO_PROXY=%q no_proxy=%q, want %q", m["NO_PROXY"], m["no_proxy"], wantNoProxy)
	}
}

func TestReadShellProxyRealShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("login-shell proxy probe is disabled on Windows")
	}

	t.Run("canceled context returns empty without spawning shell", func(t *testing.T) {
		oldCmd := shellProxyCommand
		t.Cleanup(func() { shellProxyCommand = oldCmd })
		spawned := false
		shellProxyCommand = func(ctx context.Context, script string) *exec.Cmd {
			spawned = true
			return loginShell(ctx, script)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if got := readShellProxy(ctx); got.HasProxy() || spawned {
			t.Fatalf("readShellProxy(canceled) = %+v spawned=%v, want empty and no spawn", got, spawned)
		}
	})

	t.Run("noisy stdout past max buffer still preserves trailing framed proxy", func(t *testing.T) {
		oldCmd := shellProxyCommand
		t.Cleanup(func() { shellProxyCommand = oldCmd })
		shellProxyCommand = func(ctx context.Context, script string) *exec.Cmd {
			// Emit >1 MiB of noise before running the probe script so tailBuffer wraps without dropping the frame.
			noisy := "dd if=/dev/zero bs=4096 count=320 2>/dev/null | tr '\\0' 'A'; " + script
			cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "export HTTPS_PROXY=http://127.0.0.1:7898; "+noisy)
			cmd.Stdin = nil
			return cmd
		}
		got := readShellProxy(context.Background())
		if got.HTTPSProxy != "http://127.0.0.1:7898" {
			t.Fatalf("readShellProxy(noisy) = %+v, want HTTPSProxy http://127.0.0.1:7898", got)
		}
	})

	t.Run("probe runs with cmd.Dir set to userHome", func(t *testing.T) {
		home := t.TempDir()
		realHome, err := filepath.EvalSymlinks(home)
		if err != nil {
			realHome = home
		}
		t.Setenv("HOME", home)
		oldCmd := shellProxyCommand
		t.Cleanup(func() { shellProxyCommand = oldCmd })
		pwdFile := filepath.Join(home, "seen-pwd")
		shellProxyCommand = func(ctx context.Context, _ string) *exec.Cmd {
			cmd := exec.CommandContext(ctx, "/bin/sh", "-c", `pwd > "$HOME/seen-pwd"`)
			cmd.Stdin = nil
			return cmd
		}
		_ = readShellProxy(context.Background())
		raw, err := os.ReadFile(pwdFile)
		if err != nil {
			t.Fatalf("read pwdFile: %v", err)
		}
		gotDir := strings.TrimSpace(string(raw))
		if gotReal, err := filepath.EvalSymlinks(gotDir); err == nil {
			gotDir = gotReal
		}
		if gotDir != realHome {
			t.Fatalf("shell probe cwd = %q, want %q", gotDir, realHome)
		}
	})

	t.Run("hanging shell times out and fails open without blocking", func(t *testing.T) {
		oldCmd, oldTimeout := shellProxyCommand, shellProxyTimeout
		t.Cleanup(func() { shellProxyCommand, shellProxyTimeout = oldCmd, oldTimeout })
		shellProxyTimeout = 150 * time.Millisecond
		shellProxyCommand = func(ctx context.Context, _ string) *exec.Cmd {
			return exec.CommandContext(ctx, "/bin/sh", "-c", "sleep 30")
		}
		start := time.Now()
		got := readShellProxy(context.Background())
		elapsed := time.Since(start)
		if got.HasProxy() {
			t.Fatalf("hanging shell returned proxy %+v, want empty", got)
		}
		if elapsed > 3*time.Second {
			t.Fatalf("hanging shell took %v to time out, want bounded by shellProxyTimeout", elapsed)
		}
	})

	zshPath, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh not installed")
	}

	t.Run("reads exported proxy vars from zshrc ignores banners functions unexported vars and parent env", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("ZDOTDIR", home)
		t.Setenv("SHELL", zshPath)
		// Parent env proxy must be stripped before probing so only shell rc exports are observed.
		t.Setenv("HTTP_PROXY", "http://parent.example.com:9999")
		t.Setenv("NO_PROXY", "parent.example.com")

		sourced := filepath.Join(home, ".proxy_extra")
		if err := os.WriteFile(sourced, []byte("export all_proxy=socks5h://127.0.0.1:7891\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		zshrc := strings.Join([]string{
			`echo "startup banner noise"`,
			`local_http_proxy=http://127.0.0.1:1111`,
			`HTTP_PROXY=http://127.0.0.1:2222`, // unexported shell-local variable
			`proxy_on() { export HTTP_PROXY=http://127.0.0.1:3333; }`,
			`PROXY_BASE="http://127.0.0.1:7890"`,
			`export https_proxy="$PROXY_BASE"`,
			`export NO_PROXY=".corp.example.com"`,
			`export GEMINI_API_KEY="super-secret-value"`,
			`source "$HOME/.proxy_extra"`,
		}, "\n") + "\n"
		if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte(zshrc), 0o600); err != nil {
			t.Fatal(err)
		}

		got := readShellProxy(context.Background())
		want := shellProxy{
			HTTPSProxyLower: "http://127.0.0.1:7890",
			ALLProxyLower:   "socks5h://127.0.0.1:7891",
			NoProxy:         ".corp.example.com",
		}
		if got != want {
			t.Fatalf("readShellProxy() =\n  %+v\nwant\n  %+v", got, want)
		}
	})

	t.Run("empty zshrc does not inherit parent process proxy", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("ZDOTDIR", home)
		t.Setenv("SHELL", zshPath)
		t.Setenv("HTTPS_PROXY", "http://parent.example.com:9999")
		if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte("# no proxy here\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := readShellProxy(context.Background()); got != (shellProxy{}) {
			t.Fatalf("readShellProxy() = %+v, want empty", got)
		}
	})

	if runtime.GOOS == "darwin" {
		t.Run("darwin zsh reads zprofile in addition to zshrc", func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("ZDOTDIR", home)
			t.Setenv("SHELL", zshPath)
			if err := os.WriteFile(filepath.Join(home, ".zprofile"), []byte("export HTTPS_PROXY=http://127.0.0.1:7895\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte("# no proxy here\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			got := readShellProxy(context.Background())
			if got.HTTPSProxy != "http://127.0.0.1:7895" {
				t.Fatalf("readShellProxy() = %+v, want HTTPSProxy from .zprofile", got)
			}
		})

		t.Run("launchd minimal env without SHELL still reads zshrc proxy", func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("ZDOTDIR", home)
			unsetEnv(t, "SHELL")
			t.Setenv("PATH", "/usr/bin:/bin:/usr/sbin:/sbin")
			if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte("export https_proxy=http://127.0.0.1:7896 http_proxy=http://127.0.0.1:7896\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			got := readShellProxy(context.Background())
			if got.HTTPSProxyLower != "http://127.0.0.1:7896" || got.HTTPProxyLower != "http://127.0.0.1:7896" {
				t.Fatalf("readShellProxy(launchd env) = %+v, want http/https proxy 7896", got)
			}
		})
	}

	if bashPath, err := exec.LookPath("bash"); err == nil {
		t.Run("bash login shell without zshrc reads exported proxy from bashrc", func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			unsetEnv(t, "ZDOTDIR", "ENV", "BASH_ENV")
			t.Setenv("SHELL", bashPath)
			if err := os.WriteFile(filepath.Join(home, ".bashrc"), []byte("export HTTP_PROXY=http://127.0.0.1:7897\nexport NO_PROXY=.corp.example.com\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			got := readShellProxy(context.Background())
			want := shellProxy{
				HTTPProxy: "http://127.0.0.1:7897",
				NoProxy:   ".corp.example.com",
			}
			if got != want {
				t.Fatalf("readShellProxy(bash) =\n  %+v\nwant\n  %+v", got, want)
			}
		})
	}
}
