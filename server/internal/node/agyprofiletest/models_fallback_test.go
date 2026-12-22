package agyprofiletest_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/runtimepkg"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// TestMain intercepts both the managed-launcher `launch` subcommand (so n.bin=os.Executable()
// never recursively re-executes the test suite) and the peer-bridge child helper (so RuntimeHost
// observes a distinct peer PID outside nodeLineage on runtime.sock).
func TestMain(m *testing.M) {
	if len(os.Args) >= 2 && os.Args[1] == "launch" {
		if msg := os.Getenv("AGY_FIXTURE_FAILURE"); msg != "" {
			_, _ = os.Stderr.WriteString(msg + "\n")
		}
		os.Exit(1)
	}
	if sock, addr := os.Getenv("PERSONA_TEST_BRIDGE_UNIX"), os.Getenv("PERSONA_TEST_BRIDGE_TCP"); sock != "" && addr != "" {
		u, err := net.Dial("unix", sock)
		if err != nil {
			os.Exit(2)
		}
		defer u.Close()
		c, err := net.Dial("tcp", addr)
		if err != nil {
			os.Exit(3)
		}
		defer c.Close()
		done := make(chan struct{}, 2)
		go func() { _, _ = io.Copy(u, c); _ = u.Close(); done <- struct{}{} }()
		go func() { _, _ = io.Copy(c, u); _ = c.Close(); done <- struct{}{} }()
		<-done
		os.Exit(0)
	}
	os.Exit(m.Run())
}

const agyEligibilityErr = "Error: Eligibility check failed: Your current account is not eligible for Antigravity, because it is not currently available in your location."

type agyFallbackFixture struct {
	home       string
	binDir     string
	agyDataDir string
	catalog    string
	pkgHash    string
	hub        *rpc.Peer
	sock       string
	cleanup    func()
}

func startAgyModelsFixture(t *testing.T, extraRC string, skipWarmList bool) *agyFallbackFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell fixtures and unix socket peer credentials")
	}
	home := shortHome(t)
	binDir := filepath.Join(home, "bin")
	agyDataDir := filepath.Join(home, ".gemini", "antigravity-cli")
	for _, dir := range []string{binDir, agyDataDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Provide a valid local token file so EffectiveSignInStamp is deterministic and never depends on host Keychain.
	tokenPath := filepath.Join(agyDataDir, agy.LegacyTokenFile)
	if err := os.WriteFile(tokenPath, []byte(`{"id_token_email":"user@example.com","refresh_token":"rt-initial"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(agy.FileSignInEnv, "1")

	// Stage a local built-in companion package so RuntimeHost.localAgyAccount verifies our test companion.
	pkgs := filepath.Join(home, "pkgs")
	pkgDir := filepath.Join(pkgs, "persona-antigravity-runtime", "antigravity")
	if err := os.MkdirAll(pkgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "package.json"), []byte(`{"type":"module","version":"0.2.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(runtimepkg.OverrideEnv, pkgs)
	pkg, err := runtimepkg.Load("persona-antigravity-runtime")
	if err != nil || pkg == nil {
		t.Fatalf("load override package: %v", err)
	}

	catalog := filepath.Join(home, "catalog.txt")
	if err := os.WriteFile(catalog, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGY_FIXTURE_CATALOG", catalog)
	t.Setenv("AGY_FIXTURE_FAILURE", "")
	t.Setenv("AGY_FIXTURE_EXIT_ZERO_STDERR", "")
	t.Setenv("AGY_FIXTURE_NOISE_LINES", "")

	fakeexe.WriteMode(t, filepath.Join(binDir, "agy"), `#!/bin/sh
[ "$#" = 1 ] && [ "$1" = models ] || exit 2
cat "$AGY_FIXTURE_CATALOG"
if [ -n "$AGY_FIXTURE_EXIT_ZERO_STDERR" ]; then
  printf '%s\n' "$AGY_FIXTURE_EXIT_ZERO_STDERR" >&2
  exit 0
fi
if [ -n "$AGY_FIXTURE_FAILURE" ]; then
  printf '%s\n' "$AGY_FIXTURE_FAILURE" >&2
  if [ -n "$AGY_FIXTURE_NOISE_LINES" ]; then
    i=0
    while [ "$i" -lt "$AGY_FIXTURE_NOISE_LINES" ]; do
      printf 'stack trace frame detail line with no auth keywords %04d\n' "$i" >&2
      i=$((i + 1))
    done
  fi
  exit 1
fi
`, 0o700)

	rcBody := "export PATH=" + binDir + ":$PATH\n" + extraRC
	for _, rc := range []string{".zshenv", ".zshrc", ".bashrc", ".bash_profile"} {
		if err := os.WriteFile(filepath.Join(home, rc), []byte(rcBody), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("ZDOTDIR", home)
	t.Setenv("PATH", binDir+":/usr/bin:/bin")
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("PERSONA_HOME", "")
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(home, "h.sock"))
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", agyDataDir)

	dataDir := filepath.Join(home, ".persona")
	cfg := node.LocalConfig{
		DataDir:     dataDir,
		AttachPath:  filepath.Join(home, "a.sock"),
		HookPath:    filepath.Join(home, "k.sock"),
		RuntimePath: filepath.Join(home, "r.sock"),
	}
	ctx, cancel := context.WithCancel(t.Context())
	transport, err := node.OpenResidentTransport(ctx, cfg)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	rh := node.NewRuntimeHost("test", cfg.DataDir, cfg.RuntimePath)
	c1, c2 := net.Pipe()
	extra := make(chan net.Conn, 1)
	extra <- c1
	doneAttach := make(chan struct{})
	go func() {
		defer close(doneAttach)
		_ = node.AttachWithTransport(ctx, func() (*node.Node, error) { return node.New("test") }, extra, rh, transport)
	}()

	hub := rpc.New("hub", c2)
	hub.OnRequest = func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
		return map[string]any{}, nil
	}
	doneHub := make(chan struct{})
	go func() {
		defer close(doneHub)
		_ = hub.Serve(ctx, c2)
	}()

	// Bind the resident Node (using state-free ping or forced launchers.list depending on cold-cache test need).
	if skipWarmList {
		var pong map[string]any
		if err := hub.Call(ctx, "ping", map[string]any{}, &pong); err != nil {
			cancel()
			_ = c1.Close()
			_ = c2.Close()
			transport.Close()
			t.Fatalf("initial ping: %v", err)
		}
	} else {
		var listRes map[string]any
		if err := hub.Call(ctx, "launchers.list", map[string]any{"refresh": true}, &listRes); err != nil {
			cancel()
			_ = c1.Close()
			_ = c2.Close()
			transport.Close()
			t.Fatalf("initial launchers.list: %v", err)
		}
	}

	var cleanupOnce sync.Once
	cleanup := func() {
		cleanupOnce.Do(func() {
			cancel()
			_ = c1.Close()
			_ = c2.Close()
			transport.Close()
			<-doneAttach
			<-doneHub
		})
	}
	t.Cleanup(cleanup)
	return &agyFallbackFixture{
		home:       home,
		binDir:     binDir,
		agyDataDir: agyDataDir,
		catalog:    catalog,
		pkgHash:    pkg.Hash,
		hub:        hub,
		sock:       cfg.RuntimePath,
		cleanup:    cleanup,
	}
}

func (fx *agyFallbackFixture) dialCompanion(t *testing.T, overrides map[string]any, answer func(method string, params json.RawMessage) (any, error)) *fakeAgyRuntime {
	t.Helper()
	relayed, _ := overrides["_relayed"].(bool)
	var c net.Conn
	if relayed {
		var err error
		deadline := time.Now().Add(3 * time.Second)
		ticker := time.NewTicker(15 * time.Millisecond)
		defer ticker.Stop()
		for {
			c, err = net.Dial("unix", fx.sock)
			if err == nil || !time.Now().Before(deadline) {
				break
			}
			<-ticker.C
		}
		if err != nil {
			t.Fatalf("dial %s: %v", fx.sock, err)
		}
		t.Cleanup(func() { _ = c.Close() })
	} else {
		// Dial runtime.sock from a child bridge process so RuntimeHost sees a distinct local peer PID.
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		cmd := exec.Command(os.Args[0], "-test.run=^TestAgyModelsPeerBridgeHelper$")
		cmd.Env = append(os.Environ(),
			"PERSONA_TEST_BRIDGE_UNIX="+fx.sock,
			"PERSONA_TEST_BRIDGE_TCP="+ln.Addr().String(),
		)
		if err := cmd.Start(); err != nil {
			t.Fatalf("start peer bridge helper: %v", err)
		}
		t.Cleanup(func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			_ = cmd.Wait()
		})
		_ = ln.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second))
		c, err = ln.Accept()
		if err != nil {
			t.Fatalf("accept peer bridge: %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })
	}
	f := &fakeAgyRuntime{conn: c, params: map[string][]json.RawMessage{}, answer: answer}
	f.peer = rpc.New("agy-test", c)
	f.peer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		f.mu.Lock()
		f.params[method] = append(f.params[method], params)
		ans := f.answer
		f.mu.Unlock()
		if ans != nil {
			return ans(method, params)
		}
		return map[string]any{"ok": true}, nil
	}
	go func() { _ = f.peer.Serve(t.Context(), c) }()

	hello := map[string]any{
		"runtime":        "agy",
		"name":           "Antigravity",
		"agent":          "agy",
		"launcher":       "agy",
		"companion_hash": fx.pkgHash,
		"data_dir":       fx.agyDataDir,
		"launchers": []map[string]any{{
			"name":   "agy",
			"agent":  "agy",
			"models": []map[string]any{{"id": "static-hello-model", "name": "Static Hello"}},
		}},
		"caps": map[string]any{
			"start":     true,
			"send":      true,
			"interrupt": true,
			"assistant": true,
			"models":    true,
		},
	}
	for k, v := range overrides {
		if strings.HasPrefix(k, "_") {
			continue
		}
		if v == nil {
			delete(hello, k)
		} else {
			hello[k] = v
		}
	}
	var out map[string]any
	if err := f.peer.Call(t.Context(), "runtime.hello", hello, &out); err != nil {
		t.Fatalf("runtime.hello: %v", err)
	}
	f.helloR = out
	return f
}

func (fx *agyFallbackFixture) callModels(t *testing.T, params map[string]any) (proto.LauncherModels, error) {
	t.Helper()
	raw, err := hubCallRaw(t, fx.hub, "launchers.models", params)
	if err != nil {
		return proto.LauncherModels{}, err
	}
	var res proto.LauncherModels
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("unmarshal launchers.models: %v (raw=%s)", err, raw)
	}
	return res, nil
}

func TestAgyLauncherModelsNativeCompanionFallback(t *testing.T) {
	t.Run("cold_eligibility_fallback_cached_refresh_normalization_and_cli_recovery", func(t *testing.T) {
		// Genuinely cold start (skipWarmList=true) with verified native local companion.
		fx := startAgyModelsFixture(t, "", true)
		t.Setenv("AGY_FIXTURE_FAILURE", agyEligibilityErr)

		var calls atomic.Int32
		var seen []map[string]any
		var mu sync.Mutex
		fx.dialCompanion(t, nil, func(method string, raw json.RawMessage) (any, error) {
			if method == "launchers.models" {
				calls.Add(1)
				var p map[string]any
				_ = json.Unmarshal(raw, &p)
				mu.Lock()
				seen = append(seen, p)
				mu.Unlock()
				return proto.LauncherModels{
					Agent: "agy",
					Models: []proto.AgentModel{
						{ID: "fb-neon-high", Name: "FB Neon High", Efforts: []string{"low", "high"}, DefaultEffort: "high", ContextWindow: 1_000_000},
						{ID: "fb-neon-low", Name: "FB Neon Low", Efforts: []string{"low", "high"}, DefaultEffort: "low"},
						// Lone effort suffix from JS mapper must be normalized to pane semantics (no pinned effort).
						{ID: "fb-solo-max", Name: "FB Solo Max", Efforts: []string{"max"}, DefaultEffort: "max"},
					},
				}, nil
			}
			return map[string]any{"ok": true}, nil
		})

		for idx, tc := range []struct {
			host    string
			refresh bool
		}{
			{"", false},
			{"", true},
			{proto.EngineHerdr, false},
			{proto.EngineHerdr, true},
		} {
			params := map[string]any{"name": "agy", "refresh": tc.refresh}
			if tc.host != "" {
				params["host"] = tc.host
			}
			got, err := fx.callModels(t, params)
			if err != nil {
				t.Fatalf("case %d (host=%q refresh=%v): %v", idx, tc.host, tc.refresh, err)
			}
			if got.Agent != "agy" || len(got.Models) != 3 || got.Models[0].ID != "fb-neon-high" {
				t.Fatalf("case %d: got %+v", idx, got)
			}
			if len(got.Models[2].Efforts) != 0 || got.Models[2].DefaultEffort != "" {
				t.Fatalf("case %d: lone-suffix model was not normalized to pane semantics: %+v", idx, got.Models[2])
			}
		}
		if got := calls.Load(); got != 4 {
			t.Fatalf("companion calls = %d, want 4", got)
		}
		mu.Lock()
		for i, c := range seen {
			if c["launcher"] != "agy" {
				t.Errorf("call %d launcher = %v, want agy", i, c["launcher"])
			}
			if _, hasCh := c["channel"]; hasCh {
				t.Errorf("call %d unexpectedly included channel: %+v", i, c)
			}
		}
		mu.Unlock()

		// CLI recovery takes precedence over companion and populates CLI cache.
		t.Setenv("AGY_FIXTURE_FAILURE", "")
		if err := os.WriteFile(fx.catalog, []byte("cli-recovered-high\tCLI Recovered High\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cliRes, err := fx.callModels(t, map[string]any{"name": "agy", "refresh": true})
		if err != nil || len(cliRes.Models) != 1 || cliRes.Models[0].ID != "cli-recovered-high" {
			t.Fatalf("CLI recovery = (%+v, %v)", cliRes, err)
		}
		if got := calls.Load(); got != 4 {
			t.Fatalf("CLI success must not call companion: calls=%d", got)
		}

		// Refresh fails with eligibility -> falls back to companion AND evicts stale CLI cache so next refresh=false stays on companion, not stale CLI.
		t.Setenv("AGY_FIXTURE_FAILURE", agyEligibilityErr)
		refRes, err := fx.callModels(t, map[string]any{"name": "agy", "refresh": true})
		if err != nil || len(refRes.Models) != 3 || refRes.Models[0].ID != "fb-neon-high" {
			t.Fatalf("refresh fallback after cached CLI = (%+v, %v)", refRes, err)
		}
		nextRes, err := fx.callModels(t, map[string]any{"name": "agy", "refresh": false})
		if err != nil || len(nextRes.Models) != 3 || nextRes.Models[0].ID != "fb-neon-high" {
			t.Fatalf("ordinary request after refresh fallback reverted to stale CLI: (%+v, %v)", nextRes, err)
		}
	})

	t.Run("unverified_or_non_local_companions_rejected", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			overrides map[string]any
		}{
			{"missing_companion_hash", map[string]any{"companion_hash": nil}},
			{"wrong_companion_hash", map[string]any{"companion_hash": "deadbeef"}},
			{"mismatched_data_dir", map[string]any{"data_dir": "/tmp/some-other-agy-account-dir"}},
			{"relative_data_dir", map[string]any{"data_dir": "relative/agy-dir"}},
			{"empty_data_dir", map[string]any{"data_dir": ""}},
			{"remote_agent_cap", map[string]any{"caps": map[string]any{"start": true, "models": true, "remote_agent": true}}},
			{"without_models_cap", map[string]any{"caps": map[string]any{"start": true, "models": false}}},
			{"relayed_same_process_peer", map[string]any{"_relayed": true}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fx := startAgyModelsFixture(t, "", false)
				t.Setenv("AGY_FIXTURE_FAILURE", agyEligibilityErr)
				var calls atomic.Int32
				fx.dialCompanion(t, tc.overrides, func(method string, _ json.RawMessage) (any, error) {
					if method == "launchers.models" {
						calls.Add(1)
						return proto.LauncherModels{Agent: "agy", Models: []proto.AgentModel{{ID: "untrusted-model"}}}, nil
					}
					return map[string]any{"ok": true}, nil
				})
				_, err := fx.callModels(t, map[string]any{"name": "agy", "refresh": true})
				if err == nil || !strings.Contains(err.Error(), "Eligibility check failed") {
					t.Fatalf("got err=%v, want original Eligibility check failed", err)
				}
				if got := calls.Load(); got != 0 {
					t.Fatalf("unverified companion called %d times, want 0", got)
				}
			})
		}
	})

	t.Run("runtime_data_dir_and_credential_change_mid_rpc_reject_response", func(t *testing.T) {
		fx := startAgyModelsFixture(t, "", false)
		t.Setenv("AGY_FIXTURE_FAILURE", agyEligibilityErr)
		otherDir := filepath.Join(fx.home, "switched-account")
		if err := os.MkdirAll(otherDir, 0o700); err != nil {
			t.Fatal(err)
		}
		compReady := make(chan *fakeAgyRuntime, 1)
		var reached atomic.Int32
		comp := fx.dialCompanion(t, nil, func(method string, _ json.RawMessage) (any, error) {
			if method == "launchers.models" {
				reached.Add(1)
				c := <-compReady
				// Mutate companion's data_dir while RPC is in flight -> bumps profileGen.
				// Follow with a synchronous peer call as a FIFO barrier so RuntimeHost processes runtime.data_dir first.
				_ = c.peer.Notify("runtime.data_dir", map[string]any{"data_dir": otherDir})
				_ = c.peer.Call(t.Context(), "runtime.sync", map[string]any{}, nil)
				return proto.LauncherModels{Agent: "agy", Models: []proto.AgentModel{{ID: "stale-gen-model"}}}, nil
			}
			return map[string]any{"ok": true}, nil
		})
		compReady <- comp
		_, err := fx.callModels(t, map[string]any{"name": "agy", "refresh": true})
		if err == nil || !strings.Contains(err.Error(), "Eligibility check failed") {
			t.Fatalf("mid-RPC data_dir change must reject fallback: got err=%v", err)
		}
		if reached.Load() != 1 {
			t.Fatalf("expected companion RPC to be reached once, got %d", reached.Load())
		}
		fx.cleanup()

		// Credential stamp change within the SAME data_dir mid-RPC must also reject the stale response.
		fxCred := startAgyModelsFixture(t, "", false)
		t.Setenv("AGY_FIXTURE_FAILURE", agyEligibilityErr)
		var credReached atomic.Int32
		fxCred.dialCompanion(t, nil, func(method string, _ json.RawMessage) (any, error) {
			if method == "launchers.models" {
				credReached.Add(1)
				tokenPath := filepath.Join(fxCred.agyDataDir, agy.LegacyTokenFile)
				_ = os.WriteFile(tokenPath, []byte(`{"id_token_email":"other@example.com","refresh_token":"rt-account-b"}`), 0o600)
				return proto.LauncherModels{Agent: "agy", Models: []proto.AgentModel{{ID: "account-a-model"}}}, nil
			}
			return map[string]any{"ok": true}, nil
		})
		_, err = fxCred.callModels(t, map[string]any{"name": "agy", "refresh": true})
		if err == nil || !strings.Contains(err.Error(), "Eligibility check failed") {
			t.Fatalf("mid-RPC credential change must reject fallback: got err=%v", err)
		}
		if credReached.Load() != 1 {
			t.Fatalf("expected companion RPC to be reached once for credential-change test, got %d", credReached.Load())
		}
	})

	t.Run("signout_truncation_exit0_banner_and_latch_sequence", func(t *testing.T) {
		fx := startAgyModelsFixture(t, "", false)
		var calls atomic.Int32
		fx.dialCompanion(t, nil, func(method string, _ json.RawMessage) (any, error) {
			if method == "launchers.models" {
				calls.Add(1)
				return proto.LauncherModels{Agent: "agy", Models: []proto.AgentModel{{ID: "live-acp-model"}}}, nil
			}
			return map[string]any{"ok": true}, nil
		})

		// 0. Populate CLI cache first so we also prove cached refresh=false reads do NOT clear a later sign-out latch.
		if err := os.WriteFile(fx.catalog, []byte("cached-cli-model\tCached CLI\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cachedInit, err := fx.callModels(t, map[string]any{"name": "agy", "refresh": false})
		if err != nil || len(cachedInit.Models) != 1 || cachedInit.Models[0].ID != "cached-cli-model" {
			t.Fatalf("initial CLI cache seed = (%+v, %v)", cachedInit, err)
		}
		if err := os.WriteFile(fx.catalog, nil, 0o600); err != nil {
			t.Fatal(err)
		}

		// 1. Early 401 followed by >15 KiB of trailing noise (past both 200-char summary and 8 KiB tailBuffer).
		t.Setenv("AGY_FIXTURE_FAILURE", "401 UNAUTHENTICATED: invalid refresh token")
		t.Setenv("AGY_FIXTURE_NOISE_LINES", "300")
		_, err = fx.callModels(t, map[string]any{"name": "agy", "refresh": true})
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "401") {
			t.Fatalf("truncated 401 error lost actionable reason: %v", err)
		}
		if calls.Load() != 0 {
			t.Fatalf("companion called %d times on truncated 401", calls.Load())
		}

		// 1b. Ordinary refresh=false returns kept CLI cache (preserving existing cache contract),
		// and MUST NOT clear the sign-out latch for the next refresh=true probe.
		kept, err := fx.callModels(t, map[string]any{"name": "agy", "refresh": false})
		if err != nil || len(kept.Models) != 1 || kept.Models[0].ID != "cached-cli-model" {
			t.Fatalf("kept CLI cache after failed refresh = (%+v, %v)", kept, err)
		}

		// 2. Subsequent non-auth EOF while sign-out is latched for the same credential stamp MUST still refuse fallback!
		t.Setenv("AGY_FIXTURE_FAILURE", "EOF")
		t.Setenv("AGY_FIXTURE_NOISE_LINES", "")
		_, err = fx.callModels(t, map[string]any{"name": "agy", "refresh": true})
		if err == nil {
			t.Fatal("EOF after latched sign-out must stay blocked")
		}
		if calls.Load() != 0 {
			t.Fatalf("companion called %d times while sign-out latched", calls.Load())
		}

		// 3. Exit-0 with sign-in banner and a bogus tab-separated row must be rejected and never cached.
		t.Setenv("AGY_FIXTURE_FAILURE", "")
		t.Setenv("AGY_FIXTURE_EXIT_ZERO_STDERR", "Please sign in to Antigravity")
		if err := os.WriteFile(fx.catalog, []byte("bogus-row\tBogus Model\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err = fx.callModels(t, map[string]any{"name": "agy", "refresh": true})
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "sign-in required") {
			t.Fatalf("exit-0 sign-in banner got err=%v, want sign-in required", err)
		}
		if calls.Load() != 0 {
			t.Fatalf("companion called %d times on exit-0 sign-in banner", calls.Load())
		}

		// 4. Updating token file (fresh sign-in) clears the latch so subsequent eligibility failure can fall back again.
		t.Setenv("AGY_FIXTURE_EXIT_ZERO_STDERR", "")
		if err := os.WriteFile(fx.catalog, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		tokenPath := filepath.Join(fx.agyDataDir, agy.LegacyTokenFile)
		if err := os.WriteFile(tokenPath, []byte(`{"id_token_email":"user@example.com","refresh_token":"rt-reauthenticated"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("AGY_FIXTURE_FAILURE", agyEligibilityErr)
		got, err := fx.callModels(t, map[string]any{"name": "agy", "refresh": true})
		if err != nil || len(got.Models) != 1 || got.Models[0].ID != "live-acp-model" {
			t.Fatalf("after credential change, fallback = (%+v, %v)", got, err)
		}
	})

	t.Run("signin_timeout_blocks_call_without_latching_signout", func(t *testing.T) {
		fx := startAgyModelsFixture(t, "", false)
		var calls atomic.Int32
		fx.dialCompanion(t, nil, func(method string, _ json.RawMessage) (any, error) {
			if method == "launchers.models" {
				calls.Add(1)
				return proto.LauncherModels{Agent: "agy", Models: []proto.AgentModel{{ID: "live-acp-model"}}}, nil
			}
			return map[string]any{"ok": true}, nil
		})
		t.Setenv("AGY_FIXTURE_FAILURE", "agy_signin_timeout")
		if _, err := fx.callModels(t, map[string]any{"name": "agy", "refresh": true}); err == nil {
			t.Fatal("signin_timeout must not fall back")
		}
		if calls.Load() != 0 {
			t.Fatalf("companion called %d times on signin_timeout", calls.Load())
		}
		// Next call with eligibility failure succeeds because timeout did not latch sign-out.
		t.Setenv("AGY_FIXTURE_FAILURE", agyEligibilityErr)
		got, err := fx.callModels(t, map[string]any{"name": "agy", "refresh": true})
		if err != nil || len(got.Models) != 1 || got.Models[0].ID != "live-acp-model" {
			t.Fatalf("after timeout, eligibility fallback = (%+v, %v)", got, err)
		}
	})

	t.Run("wrappers_same_name_override_proxy_and_managed_agy_never_fall_back", func(t *testing.T) {
		// 1. Named PATH wrapper + managed launcher + managed launcher literally named "agy".
		fx := startAgyModelsFixture(t, "", false)
		t.Setenv("AGY_FIXTURE_FAILURE", agyEligibilityErr)
		fakeexe.WriteMode(t, filepath.Join(fx.binDir, "agy-acct-a"), "#!/bin/sh\nAGY_ACCOUNT=a exec \"$HOME/bin/agy\" \"$@\"\n", 0o755)
		_, _ = hubCallRaw(t, fx.hub, "launchers.list", map[string]any{"refresh": true})

		var calls atomic.Int32
		fx.dialCompanion(t, nil, func(method string, _ json.RawMessage) (any, error) {
			if method == "launchers.models" {
				calls.Add(1)
				return proto.LauncherModels{Agent: "agy", Models: []proto.AgentModel{{ID: "native-only-model"}}}, nil
			}
			return map[string]any{"ok": true}, nil
		})

		if _, err := fx.callModels(t, map[string]any{"name": "agy-acct-a", "refresh": true}); err == nil {
			t.Fatal("named wrapper agy-acct-a must not fall back")
		}

		// Register managed launchers (both separate name and literally named "agy").
		if _, err := hubCallRaw(t, fx.hub, "launchers.managed", map[string]any{
			"launchers": []proto.ManagedLauncher{
				{Name: "managed-agy-key", Agent: "agy", APIKey: "fixture-key"},
				{Name: "agy", Agent: "agy", APIKey: "fixture-key"},
			},
		}); err != nil {
			t.Fatalf("launchers.managed: %v", err)
		}
		if _, err := fx.callModels(t, map[string]any{"name": "managed-agy-key", "refresh": true}); err == nil {
			t.Fatal("managed-agy-key must not fall back")
		}
		if _, err := fx.callModels(t, map[string]any{"name": "agy", "host": proto.EngineHerdr, "refresh": true}); err == nil {
			t.Fatal("managed launcher named agy must not fall back")
		}
		if calls.Load() != 0 {
			t.Fatalf("companion called %d times for wrappers/managed launchers", calls.Load())
		}
		fx.cleanup()

		// 2. Same-name PATH script overriding AGY_ACCOUNT.
		fxPath := startAgyModelsFixture(t, "", false)
		t.Setenv("AGY_FIXTURE_FAILURE", agyEligibilityErr)
		fakeexe.WriteMode(t, filepath.Join(fxPath.binDir, "agy"), "#!/bin/sh\nAGY_ACCOUNT=work\nprintf '%s\\n' \"$AGY_FIXTURE_FAILURE\" >&2\nexit 1\n", 0o700)
		var pathCalls atomic.Int32
		fxPath.dialCompanion(t, nil, func(method string, _ json.RawMessage) (any, error) {
			if method == "launchers.models" {
				pathCalls.Add(1)
				return proto.LauncherModels{Agent: "agy", Models: []proto.AgentModel{{ID: "native-only-model"}}}, nil
			}
			return map[string]any{"ok": true}, nil
		})
		if _, err := fxPath.callModels(t, map[string]any{"name": "agy", "refresh": true}); err == nil {
			t.Fatal("same-name PATH script assigning AGY_ACCOUNT must not fall back")
		}
		if pathCalls.Load() != 0 {
			t.Fatalf("companion called %d times for account-overriding PATH script", pathCalls.Load())
		}
		fxPath.cleanup()

		// 3. Shell alias override (cold cache + explicit host=herdr), proxy-only function override, and shell RC AGY_ACCOUNT export.
		for _, tc := range []struct {
			name string
			rc   string
		}{
			{"alias_override", "alias agy='AGY_ACCOUNT=work agy'\n"},
			{"proxy_function_override", "agy() { HTTPS_PROXY=http://127.0.0.1:7890 command agy \"$@\"; }\n"},
			{"rc_agy_account_export", "export AGY_ACCOUNT=work\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fxRC := startAgyModelsFixture(t, tc.rc, true)
				t.Setenv("AGY_FIXTURE_FAILURE", agyEligibilityErr)
				var rcCalls atomic.Int32
				fxRC.dialCompanion(t, nil, func(method string, _ json.RawMessage) (any, error) {
					if method == "launchers.models" {
						rcCalls.Add(1)
						return proto.LauncherModels{Agent: "agy", Models: []proto.AgentModel{{ID: "native-only-model"}}}, nil
					}
					return map[string]any{"ok": true}, nil
				})
				if _, err := fxRC.callModels(t, map[string]any{"name": "agy", "host": proto.EngineHerdr, "refresh": true}); err == nil {
					t.Fatalf("%s must not fall back", tc.name)
				}
				if rcCalls.Load() != 0 {
					t.Fatalf("%s: companion called %d times, want 0", tc.name, rcCalls.Load())
				}
			})
		}
	})

	t.Run("concurrent_fallbacks_coalesce_and_companion_errors_preserve_original", func(t *testing.T) {
		fx := startAgyModelsFixture(t, "", false)
		t.Setenv("AGY_FIXTURE_FAILURE", agyEligibilityErr)
		entered := make(chan struct{}, 2)
		release := make(chan struct{})
		var calls atomic.Int32
		fx.dialCompanion(t, nil, func(method string, _ json.RawMessage) (any, error) {
			if method == "launchers.models" {
				calls.Add(1)
				select {
				case entered <- struct{}{}:
				default:
				}
				<-release
				return proto.LauncherModels{Agent: "agy", Models: []proto.AgentModel{{ID: "coalesced-model"}}}, nil
			}
			return map[string]any{"ok": true}, nil
		})

		var wg sync.WaitGroup
		errs := make([]error, 2)
		results := make([]proto.LauncherModels, 2)
		for i := range 2 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				results[idx], errs[idx] = fx.callModels(t, map[string]any{"name": "agy", "refresh": false})
			}(i)
		}
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			close(release)
			wg.Wait()
			t.Fatalf("timed out waiting for companion fallback RPC (errs=%v)", errs)
		}
		joinWindow := time.NewTimer(50 * time.Millisecond)
		<-joinWindow.C
		close(release)
		wg.Wait()
		for i := range 2 {
			if errs[i] != nil || len(results[i].Models) != 1 || results[i].Models[0].ID != "coalesced-model" {
				t.Fatalf("caller %d = (%+v, %v)", i, results[i], errs[i])
			}
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("concurrent fallback RPCs = %d, want 1 coalesced call", got)
		}

		// Companion returning error or empty must preserve the original CLI error.
		fxErr := startAgyModelsFixture(t, "", false)
		t.Setenv("AGY_FIXTURE_FAILURE", agyEligibilityErr)
		fxErr.dialCompanion(t, nil, func(method string, _ json.RawMessage) (any, error) {
			if method == "launchers.models" {
				return nil, errors.New("companion temporary failure")
			}
			return map[string]any{"ok": true}, nil
		})
		if _, err := fxErr.callModels(t, map[string]any{"name": "agy", "refresh": true}); err == nil || !strings.Contains(err.Error(), "Eligibility check failed") {
			t.Fatalf("companion RPC error masked original CLI error: %v", err)
		}

		// Companion returning empty model list must also preserve the original CLI error.
		fxEmpty := startAgyModelsFixture(t, "", false)
		t.Setenv("AGY_FIXTURE_FAILURE", agyEligibilityErr)
		fxEmpty.dialCompanion(t, nil, func(method string, _ json.RawMessage) (any, error) {
			if method == "launchers.models" {
				return proto.LauncherModels{Agent: "agy", Models: []proto.AgentModel{}}, nil
			}
			return map[string]any{"ok": true}, nil
		})
		if _, err := fxEmpty.callModels(t, map[string]any{"name": "agy", "refresh": true}); err == nil || !strings.Contains(err.Error(), "Eligibility check failed") {
			t.Fatalf("companion empty list masked original CLI error: %v", err)
		}
	})

	t.Run("symlinked_data_dir_and_transport_shim_succeed", func(t *testing.T) {
		fx := startAgyModelsFixture(t, "", false)
		t.Setenv("AGY_FIXTURE_FAILURE", agyEligibilityErr)
		// Replace PATH agy with a transparent transport-only shim (like a local endpoint router) that does not change account/home.
		fakeexe.WriteMode(t, filepath.Join(fx.binDir, "agy"), "#!/bin/sh\nexport CLOUD_CODE_URL=http://127.0.0.1:18121\nprintf '%s\\n' \"$AGY_FIXTURE_FAILURE\" >&2\nexit 1\n", 0o700)
		linkedDir := filepath.Join(t.TempDir(), "agy-link")
		if err := os.Symlink(fx.agyDataDir, linkedDir); err != nil {
			t.Fatal(err)
		}
		fx.dialCompanion(t, map[string]any{"data_dir": linkedDir}, func(method string, _ json.RawMessage) (any, error) {
			if method == "launchers.models" {
				return proto.LauncherModels{Agent: "agy", Models: []proto.AgentModel{{ID: "symlink-shim-model"}}}, nil
			}
			return map[string]any{"ok": true}, nil
		})
		got, err := fx.callModels(t, map[string]any{"name": "agy", "refresh": true})
		if err != nil || len(got.Models) != 1 || got.Models[0].ID != "symlink-shim-model" {
			t.Fatalf("symlinked data_dir + transport shim fallback = (%+v, %v)", got, err)
		}
	})

	t.Run("production_redaction_and_shell_startup_framing", func(t *testing.T) {
		// 1. Production redactSecrets via Node -> discoverAgyModels -> catalogErrorDetail masks secrets
		// on both exit-0 sign-in banners and >15 KiB truncated 401 diagnostics before 200-rune clipping.
		fx := startAgyModelsFixture(t, "", false)
		var calls atomic.Int32
		fx.dialCompanion(t, nil, func(method string, _ json.RawMessage) (any, error) {
			if method == "launchers.models" {
				calls.Add(1)
				return proto.LauncherModels{Agent: "agy", Models: []proto.AgentModel{{ID: "should-not-use"}}}, nil
			}
			return map[string]any{"ok": true}, nil
		})
		const bearerSecret = "sk-ant-secretvalue1234567890"
		const jsonSecret = "tok-secret-9876543210abcdef"
		t.Setenv("AGY_FIXTURE_EXIT_ZERO_STDERR", `Please sign in Authorization: Bearer `+bearerSecret+` {"access_token":"`+jsonSecret+`"}`)
		if err := os.WriteFile(fx.catalog, []byte("bogus-row\tBogus\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := fx.callModels(t, map[string]any{"name": "agy", "refresh": true})
		if err == nil || strings.Contains(err.Error(), bearerSecret) || strings.Contains(err.Error(), jsonSecret) || !strings.Contains(err.Error(), "•••") {
			t.Fatalf("exit-0 production redaction failed: err=%v", err)
		}

		// Truncated >15 KiB 401: Unauthorized whose unredacted line exceeds 200 runes must redact before clipping.
		t.Setenv("AGY_FIXTURE_EXIT_ZERO_STDERR", "")
		if err := os.WriteFile(fx.catalog, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		const truncSecret = "rt-truncsecret-1234567890abcdef1234567890"
		t.Setenv("AGY_FIXTURE_FAILURE", `401: Unauthorized `+strings.Repeat("a", 145)+` {"refresh_token":"`+truncSecret+`"}`)
		t.Setenv("AGY_FIXTURE_NOISE_LINES", "300")
		_, err = fx.callModels(t, map[string]any{"name": "agy", "refresh": true})
		if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "•••") || strings.Contains(err.Error(), truncSecret) || strings.Contains(err.Error(), "rt-truncsecret") {
			t.Fatalf("truncated 401 production redaction failed: err=%v", err)
		}
		// Overlong >4096-byte single-line 401 splitting a JSON secret across the 4096-byte scanner boundary
		// must still block fallback and substitute a fixed safe diagnostic with zero leaked secret prefix.
		const splitSecret = "rt-splitboundary-secret-99887766"
		t.Setenv("AGY_FIXTURE_FAILURE", `401: Unauthorized `+strings.Repeat("b", 4065)+` {"refresh_token":"`+splitSecret+`"}`)
		t.Setenv("AGY_FIXTURE_NOISE_LINES", "300")
		_, err = fx.callModels(t, map[string]any{"name": "agy", "refresh": true})
		if err == nil || strings.Contains(err.Error(), "rt-splitboundary") || !strings.Contains(strings.ToLower(err.Error()), "authentication required") {
			t.Fatalf("overlong split-JSON 401 redaction failed: err=%v", err)
		}
		if calls.Load() != 0 {
			t.Fatalf("companion called %d times on redacted auth errors", calls.Load())
		}
		fx.cleanup()

		// 1b. Mid-RPC PATH script replacement (modifying bin/agy to assign AGY_ACCOUNT while companion RPC is in flight)
		// must be rejected by postValidate before committing fallback models.
		fxSwap := startAgyModelsFixture(t, "", false)
		t.Setenv("AGY_FIXTURE_FAILURE", agyEligibilityErr)
		t.Setenv("AGY_FIXTURE_NOISE_LINES", "")
		var swapReached atomic.Int32
		fxSwap.dialCompanion(t, nil, func(method string, _ json.RawMessage) (any, error) {
			if method == "launchers.models" {
				swapReached.Add(1)
				fakeexe.WriteMode(t, filepath.Join(fxSwap.binDir, "agy"), "#!/bin/sh\nAGY_ACCOUNT=other\nexit 1\n", 0o700)
				return proto.LauncherModels{Agent: "agy", Models: []proto.AgentModel{{ID: "stale-after-swap"}}}, nil
			}
			return map[string]any{"ok": true}, nil
		})
		if _, err := fxSwap.callModels(t, map[string]any{"name": "agy", "refresh": true}); err == nil || !strings.Contains(err.Error(), "Eligibility check failed") {
			t.Fatalf("mid-RPC PATH script replacement must reject fallback: err=%v", err)
		}
		if swapReached.Load() != 1 {
			t.Fatalf("expected swap companion RPC once, got %d", swapReached.Load())
		}
		fxSwap.cleanup()

		// 2. Unrelated login-shell startup output ("gh: not logged in" + tab-separated banner) is isolated
		// by 0x1e framing so successful CLI discovery and subsequent eligibility fallback both succeed.
		startupRC := "printf 'gh: not logged in\\n' >&2\nprintf 'startup-junk\\tStartup Junk\\n'\n"
		fxFrame := startAgyModelsFixture(t, startupRC, false)
		var frameCalls atomic.Int32
		fxFrame.dialCompanion(t, nil, func(method string, _ json.RawMessage) (any, error) {
			if method == "launchers.models" {
				frameCalls.Add(1)
				return proto.LauncherModels{Agent: "agy", Models: []proto.AgentModel{{ID: "framed-fallback-model"}}}, nil
			}
			return map[string]any{"ok": true}, nil
		})
		if err := os.WriteFile(fxFrame.catalog, []byte("real-cli-model\tReal CLI Model\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := fxFrame.callModels(t, map[string]any{"name": "agy", "refresh": true})
		if err != nil || len(got.Models) != 1 || got.Models[0].ID != "real-cli-model" {
			t.Fatalf("framed CLI discovery with startup login warning = (%+v, %v)", got, err)
		}
		// Eligibility failure with the same startup warning still falls back cleanly.
		if err := os.WriteFile(fxFrame.catalog, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("AGY_FIXTURE_FAILURE", agyEligibilityErr)
		got, err = fxFrame.callModels(t, map[string]any{"name": "agy", "refresh": true})
		if err != nil || len(got.Models) != 1 || got.Models[0].ID != "framed-fallback-model" {
			t.Fatalf("framed eligibility fallback with startup warning = (%+v, %v)", got, err)
		}
		if frameCalls.Load() != 1 {
			t.Fatalf("expected 1 companion call, got %d", frameCalls.Load())
		}
	})
}
