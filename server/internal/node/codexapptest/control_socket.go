package codexapptest

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testhome"
)

// SocketRegistry drives the node's actual registry against a private app-server fixture.
type SocketRegistry struct {
	Home        string
	Serve       http.HandlerFunc
	Count       func(string) int
	Connections func() (int, int)
	Wait        func(*testing.T, string, func() bool)
	Configure   func(proto.CodexConfig)
	Discover    func()
	Inventory   func() proto.CodexConfig
	Attach      func(context.Context, []proto.CodexServer)
	Register    func() string
	Process     func(string)
	Owner       func(string, string) bool
	Remote      func(string) <-chan struct{}
	Ready       func(string, string) bool
	Close       func(string)
}

func listen(t *testing.T, socket string) net.Listener {
	t.Helper()
	ln, err := osproc.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	if runtime.GOOS != "windows" {
		if err := os.Chmod(socket, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return ln
}

func serveSocket(t *testing.T, socket string, handler http.HandlerFunc) {
	t.Helper()
	ln := listen(t, socket)
	server := &http.Server{Handler: handler}
	go server.Serve(ln)
	t.Cleanup(func() { server.Close() })
}

func socketHome(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(testhome.ShortTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	return home
}

// LinkHome creates a second spelling of a temporary Codex home.
func LinkHome(t *testing.T, home string) string {
	t.Helper()
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(testhome.ShortTempDir(t), "linked")
	if err := os.Symlink(home, alias); err != nil {
		t.Fatal(err)
	}
	return alias
}

func (r SocketRegistry) controlSocket(t *testing.T) (string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Unix home symlink fixture")
	}
	alias := LinkHome(t, r.Home)
	endpoint := codexhome.ControlEndpoint(r.Home)
	socket := strings.TrimPrefix(endpoint, "unix://")
	if err := os.Mkdir(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	serveSocket(t, socket, r.Serve)
	return alias, endpoint
}

func CheckControlSocketAlias(t *testing.T, r SocketRegistry) {
	alias, endpoint := r.controlSocket(t)
	saved := proto.CodexServer{ID: "work", Name: "Work", Home: alias, Endpoint: codexhome.ControlEndpoint(alias)}
	id := r.Register()
	cfg := proto.CodexConfig{Servers: []proto.CodexServer{saved}, Joined: map[string]string{id: saved.ID}}
	for range 2 {
		r.Configure(cfg)
		r.Discover()
		got := r.Inventory()
		r.Attach(t.Context(), got.Servers)
		r.Wait(t, "all registered connections initialized", func() bool { return r.Count("initialize") >= len(got.Servers) })
		if open, accepted := r.Connections(); open != 1 || accepted != 1 {
			t.Fatalf("one control socket has %d open connections, %d accepted, %d registry entries", open, accepted, len(got.Servers))
		}
		want := proto.CodexServer{ID: saved.ID, Name: saved.Name, Home: r.Home, Endpoint: endpoint}
		if !slices.Equal(got.Servers, []proto.CodexServer{want}) || got.Joined[id] != saved.ID {
			t.Fatalf("servers = %+v, joined = %v", got.Servers, got.Joined)
		}
	}
	r.Wait(t, "one owner on the control route", func() bool { return r.Owner(id, endpoint) })
	r.Close(saved.ID)
}

func CheckLateControlAlias(t *testing.T, r SocketRegistry) {
	alias, endpoint := r.controlSocket(t)
	r.Configure(proto.CodexConfig{Homes: []string{r.Home}})
	r.Discover()
	before := r.Inventory().Servers
	if len(before) != 1 {
		t.Fatalf("discovered servers = %+v", before)
	}
	r.Attach(t.Context(), before)
	r.Wait(t, "discovered route ready", func() bool { return r.Ready(before[0].ID, endpoint) })
	old := r.Remote(before[0].ID)
	named := proto.CodexServer{ID: "work", Home: r.Home, Endpoint: codexhome.ControlEndpoint(alias)}
	r.Configure(proto.CodexConfig{Servers: []proto.CodexServer{named}})
	select {
	case <-old:
	default:
		t.Fatal("superseded discovery still connected")
	}
	r.Attach(t.Context(), before) // a stale snapshot must not reattach the retired ID
	if r.Remote(before[0].ID) != nil {
		t.Fatal("stale inventory reopened the discovered route")
	}
	r.Attach(t.Context(), r.Inventory().Servers)
	r.Wait(t, "named route ready", func() bool { return r.Ready(named.ID, endpoint) })
	r.Close(named.ID)
}

func CheckSocketBoundaries(t *testing.T, r SocketRegistry) {
	const otherThread = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	alias, endpoint := r.controlSocket(t)
	home := r.Home
	socket := strings.TrimPrefix(endpoint, "unix://")
	other := filepath.Join(home, "other.sock")
	listen(t, other)
	untrusted := filepath.Join(home, "untrusted.sock")
	if err := os.Symlink(socket, untrusted); err != nil {
		t.Fatal(err)
	}
	otherHome := socketHome(t)
	r.Configure(proto.CodexConfig{Servers: []proto.CodexServer{
		{ID: "different-home", Home: otherHome, Endpoint: endpoint},
		{ID: "different-socket", Home: home, Endpoint: "unix://" + other},
		{ID: "untrusted", Home: home, Endpoint: "unix://" + untrusted},
	}})
	r.Configure(proto.CodexConfig{Homes: []string{home}})
	r.Discover()
	got := r.Inventory()
	if len(got.Servers) != 4 || got.Servers[3].Home != home || got.Servers[3].Endpoint != endpoint {
		t.Fatalf("expected one additional control route for this home, got %+v", got.Servers)
	}
	if _, _, err := codexdaemon.ValidateEndpoint(got.Servers[2].Endpoint); err == nil {
		t.Fatal("registry bypassed socket symlink validation")
	}
	r.Process(codexhome.ControlEndpoint(alias))

	// The hub can return both an older discovery and a named server after local discovery ran.
	named := proto.CodexServer{ID: "work", Home: home, Endpoint: endpoint}
	previous := proto.CodexServer{ID: "discovered-old", Home: home, Endpoint: codexhome.ControlEndpoint(alias)}
	cfg := proto.CodexConfig{Servers: []proto.CodexServer{previous, named},
		Joined: map[string]string{historyThread: previous.ID, otherThread: got.Servers[3].ID}}
	for range 2 {
		r.Configure(cfg)
		r.Discover()
		got = r.Inventory()
		if len(got.Servers) != 4 || got.Servers[3] != named || got.Joined[historyThread] != named.ID || got.Joined[otherThread] != named.ID {
			t.Fatalf("servers = %+v, joined = %v", got.Servers, got.Joined)
		}
	}
	second := proto.CodexServer{ID: "second", Home: home, Endpoint: codexhome.ControlEndpoint(alias)}
	r.Configure(proto.CodexConfig{Servers: []proto.CodexServer{second}, Joined: map[string]string{otherThread: second.ID}})
	got = r.Inventory()
	if len(got.Servers) != 5 || got.Joined[historyThread] != named.ID || got.Joined[otherThread] != second.ID {
		t.Fatal("combined two explicit instance IDs or moved their joins")
	}
}

func CheckPrivateSocket(t *testing.T, makePrivateDir func(string) error, serve http.HandlerFunc, count func(string) int, connect func(string)) {
	t.Helper()
	// A Unix socket path must fit sun_path (104 bytes on macOS); TempDir under /var/folders with this test's name does not.
	// Use a private temporary directory on Windows too.
	dir := testhome.ShortTempDir(t)
	if makePrivateDir != nil { // Windows: %TEMP% may grant others too, and the node takes only a socket of this user's alone
		dir = filepath.Join(dir, "s")
		if err := makePrivateDir(dir); err != nil {
			t.Fatal(err)
		}
	}
	socket := filepath.Join(dir, "server.sock")
	serveSocket(t, socket, serve)
	connect("unix://" + socket)
	if count("initialize") != 1 || count("thread/resume") != 0 {
		t.Fatal("Unix transport did not initialize exactly once")
	}
	// Windows has no mode bits: codexdaemon.PrivateSocket reads the access list there, which chmod leaves.
	if runtime.GOOS != "windows" {
		_ = os.Chmod(socket, 0666)
		if _, _, err := codexdaemon.ValidateEndpoint("unix://" + socket); err == nil {
			t.Fatal("accepted insecure socket")
		}
	}
}
