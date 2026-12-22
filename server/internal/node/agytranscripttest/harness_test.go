package agytranscripttest_test

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/rpc"
)

// These fixtures live in their own test package, so they do not inherit the node root package's TestMain
// (throw-away HOME and cleared developer locators). Every fixture therefore builds its own home and a PATH that
// contains only the fixture's empty bin directory and the operating system's standard shell directories: a real
// agy/codex installation elsewhere on the host must not affect a scenario.
//
// newAgyFixtureHome registers its t.Setenv cleanups before startNodeRPC registers the connection teardown. Cleanups
// run last-in-first-out, so the RPC context is cancelled, both ends are closed and both Serve goroutines have
// exited before the environment is restored. TestMain removes the homes only after every -count repetition: node's
// launcher discovery is process-global and can remember a fake agy path from an earlier repetition, so deleting that
// path at the end of one test would make the next repetition fail closed.
type agyFixtureHome struct {
	dir    string
	agyDir string
}

var fixtureHomeRoot string

func TestMain(m *testing.M) {
	base := ""
	if runtime.GOOS != "windows" {
		if _, err := os.Stat("/tmp"); err == nil {
			base = "/tmp" // keep Unix socket paths short
		}
	}
	root, err := os.MkdirTemp(base, "agy-tt-homes-")
	if err != nil {
		panic(err)
	}
	fixtureHomeRoot = root
	code := m.Run()
	_ = os.RemoveAll(root)
	os.Exit(code)
}

func newAgyFixtureHome(t *testing.T, agyRel string) agyFixtureHome {
	t.Helper()
	dir, err := os.MkdirTemp(fixtureHomeRoot, "home-")
	if err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	agyDir := filepath.Join(dir, filepath.FromSlash(agyRel))
	_, legacyHome := compat.EnvNames("PERSONA_HOME")
	vars := map[string]string{
		"HOME":                              dir,
		"USERPROFILE":                       dir,
		"XDG_CONFIG_HOME":                   filepath.Join(dir, "xdg"),
		"XDG_DATA_HOME":                     filepath.Join(dir, "xdg-data"),
		"XDG_CACHE_HOME":                    filepath.Join(dir, "xdg-cache"),
		"XDG_STATE_HOME":                    filepath.Join(dir, "xdg-state"),
		"ZDOTDIR":                           dir,
		"PERSONA_HOME":                      dir,
		legacyHome:                          dir,
		"HERDR_CONFIG_PATH":                 "",
		"HERDR_SOCKET_PATH":                 filepath.Join(dir, "herdr.sock"),
		"ANTIGRAVITY_CLI_CONFIG_DIR":        agyDir,
		"PERSONA_SKILLS_DIR":                filepath.Join(dir, "skills"),
		"PERSONA_PLUGIN_SKILLS_DIR":         filepath.Join(dir, "plugin-skills"),
		"CLAUDE_CONFIG_DIR":                 "",
		"CODEX_HOME":                        "",
		"CURSOR_HOME":                       "",
		"PERSONA_CURSOR_HOME":               "",
		"PERSONA_MANAGED_LAUNCHER_SETTINGS": "",
		"PERSONA_MANAGED_LAUNCHER_CONFIG":   "",
	}
	for name, value := range vars {
		t.Setenv(name, value)
	}
	t.Setenv("PATH", controlledFixturePath(binDir))
	return agyFixtureHome{dir: dir, agyDir: agyDir}
}

func controlledFixturePath(binDir string) string {
	standard := []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin"}
	if runtime.GOOS == "windows" {
		systemRoot := os.Getenv("SystemRoot")
		if systemRoot == "" {
			systemRoot = `C:\Windows`
		}
		standard = []string{filepath.Join(systemRoot, "System32"), systemRoot}
	}
	return strings.Join(append([]string{binDir}, standard...), string(os.PathListSeparator))
}

const (
	fixtureRPCReadyTimeout = 5 * time.Second
	fixtureRPCCallTimeout  = 10 * time.Second
	fixtureRPCStopTimeout  = 10 * time.Second
)

type nodeRPCOptions struct {
	peerName    string
	callTimeout time.Duration
	onEvent     func(method string, params json.RawMessage)
	// serve defaults to host.Serve over the pipe. The parity fixture uses ServeStandalone with runtime sockets.
	serve func(ctx context.Context, host *node.Node, device net.Conn) error
}

type nodeRPCFixture struct {
	t            *testing.T
	ctx          context.Context
	cancel       context.CancelFunc
	manager      net.Conn
	device       net.Conn
	peer         *rpc.Peer
	callTimeout  time.Duration
	nodeDone     chan struct{}
	peerDone     chan struct{}
	nodeServeErr error
}

func startNodeRPC(t *testing.T, opts nodeRPCOptions) *nodeRPCFixture {
	t.Helper()
	host, err := node.New("test")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	device, manager := net.Pipe()
	peerName := opts.peerName
	if peerName == "" {
		peerName = "fixture-manager"
	}
	peer := rpc.New(peerName, manager)
	peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "state.load" {
			return map[string]any{"sessions": map[string]any{}}, nil
		}
		return struct{}{}, nil
	}
	if opts.onEvent != nil {
		peer.OnEvent = opts.onEvent
	}
	serve := opts.serve
	if serve == nil {
		serve = func(ctx context.Context, host *node.Node, device net.Conn) error {
			return host.Serve(ctx, device, device, nil)
		}
	}
	f := &nodeRPCFixture{
		t: t, ctx: ctx, cancel: cancel, manager: manager, device: device, peer: peer,
		callTimeout: opts.callTimeout, nodeDone: make(chan struct{}), peerDone: make(chan struct{}),
	}
	if f.callTimeout == 0 {
		f.callTimeout = fixtureRPCCallTimeout
	}
	go func() {
		defer close(f.nodeDone)
		f.nodeServeErr = serve(ctx, host, device)
	}()
	go func() {
		defer close(f.peerDone)
		_ = peer.Serve(ctx, manager)
	}()
	t.Cleanup(f.stop)
	f.waitReady()
	return f
}

func (f *nodeRPCFixture) waitReady() {
	f.t.Helper()
	deadline := time.Now().Add(fixtureRPCReadyTimeout)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	var lastErr error
	for {
		callCtx, stop := context.WithTimeout(f.ctx, f.callTimeout)
		var info struct{}
		lastErr = f.peer.Call(callCtx, "node.info", struct{}{}, &info)
		stop()
		if lastErr == nil {
			return
		}
		if time.Now().After(deadline) {
			select {
			case <-f.nodeDone:
				f.t.Fatalf("node RPC did not become ready: %v (serve exited: %v)", lastErr, f.nodeServeErr)
			default:
			}
			f.t.Fatalf("node RPC did not become ready: %v", lastErr)
		}
		<-ticker.C
	}
}

func (f *nodeRPCFixture) call(method string, params, out any) error {
	return f.callContext(f.ctx, method, params, out)
}

func (f *nodeRPCFixture) callContext(ctx context.Context, method string, params, out any) error {
	if ctx == nil {
		ctx = f.ctx
	}
	callCtx, stop := context.WithTimeout(ctx, f.callTimeout)
	defer stop()
	return f.peer.Call(callCtx, method, params, out)
}

// stop runs as a t.Cleanup. It must stay in this order: cancel the context, close both pipe ends, then wait for the
// node and manager Serve goroutines. Only after it returns do the t.Setenv cleanups restore the host environment.
func (f *nodeRPCFixture) stop() {
	f.cancel()
	_ = f.manager.Close()
	_ = f.device.Close()
	for _, done := range []struct {
		name string
		ch   <-chan struct{}
	}{
		{"fixture Node", f.nodeDone},
		{"fixture manager peer", f.peerDone},
	} {
		select {
		case <-done.ch:
		case <-time.After(fixtureRPCStopTimeout):
			f.t.Errorf("%s did not stop within %s", done.name, fixtureRPCStopTimeout)
		}
	}
}
