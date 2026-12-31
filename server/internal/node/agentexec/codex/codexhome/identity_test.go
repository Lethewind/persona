package codexhome

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestIdentityHelpers(t *testing.T) {
	if got := ControlEndpoint(""); got != "" {
		t.Fatalf("empty control endpoint = %q", got)
	}
	control := ControlEndpoint("/tmp/home")
	if control != "unix:///tmp/home/app-server-control/app-server-control.sock" {
		t.Fatalf("control endpoint = %q", control)
	}
	for _, endpoint := range []string{"", "stdio://", "off"} {
		if got := ResolvedEndpoint("/tmp/home", endpoint, control); got != "" {
			t.Fatalf("endpoint %q resolved to %q", endpoint, got)
		}
	}
	if got := ResolvedEndpoint("/tmp/home", "unix://", control); got != control {
		t.Fatalf("unix endpoint = %q, want %q", got, control)
	}
	if got := ResolvedEndpoint("/tmp/home", "ws://example", control); got != "ws://example" {
		t.Fatalf("remote endpoint = %q", got)
	}
	if got := SourceID("/tmp/home", "raw", "/tmp/home"); got != "raw" {
		t.Fatalf("legacy source id = %q", got)
	}
	id := SourceID("/tmp/home", "raw", "/tmp/legacy")
	if len(id) != 37 || id[:5] != "c0de-" || id != SourceID("/tmp/home", "raw", "/tmp/legacy") {
		t.Fatalf("opaque source id = %q", id)
	}
}

func TestMergeControlServersKeepsDistinctJoins(t *testing.T) {
	home := t.TempDir()
	endpoint := ControlEndpoint(home)
	first := proto.CodexServer{ID: "discovered-first", Home: home, Endpoint: endpoint}
	second := proto.CodexServer{ID: "discovered-second", Home: home, Endpoint: endpoint}
	other := proto.CodexServer{ID: "discovered-other", Home: home, Endpoint: "unix://" + filepath.Join(home, "other.sock")}
	cfg := proto.CodexConfig{
		Servers: []proto.CodexServer{first, second, other},
		Joined:  map[string]string{"one": first.ID, "two": second.ID, "three": other.ID},
	}
	if retired := MergeControlServers(&cfg); !slices.Equal(retired, []string{second.ID}) ||
		!slices.Equal(cfg.Servers, []proto.CodexServer{first, other}) ||
		cfg.Joined["one"] != first.ID || cfg.Joined["two"] != first.ID || cfg.Joined["three"] != other.ID {
		t.Fatalf("retired %v, servers %+v, joins %v", retired, cfg.Servers, cfg.Joined)
	}
	for _, id := range []string{"work", "personal"} {
		RegisterServer(&cfg, proto.CodexServer{ID: id, Home: home, Endpoint: endpoint})
	}
	if retired := MergeControlServers(&cfg); len(retired) != 0 || len(cfg.Servers) != 4 || cfg.Joined["one"] != first.ID {
		t.Fatalf("redirected an ambiguous join: retired %v, joins %v", retired, cfg.Joined)
	}
}

func TestIsDefaultHomeIncludesSymlinkIdentity(t *testing.T) {
	if IsDefaultHome("", "/tmp/default", "") {
		t.Fatal("empty canonical home matched")
	}
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if !IsDefaultHome(real, real, "") {
		t.Fatal("exact default path did not match")
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(real, link); err == nil && !IsDefaultHome(link, real, "") {
		t.Fatal("symlink to the default directory did not match")
	}
}

func TestCloneConfigAndActivityDecisions(t *testing.T) {
	cfg := proto.CodexConfig{
		BlockedIDs: []string{"b"},
		Homes:      []string{"h"},
		Servers:    []proto.CodexServer{{ID: "s"}},
		Joined:     map[string]string{"chat": "s"},
	}
	clone := CloneConfig(cfg)
	clone.BlockedIDs[0] = "changed"
	clone.Homes[0] = "changed"
	clone.Servers[0].ID = "changed"
	clone.Joined["chat"] = "changed"
	if cfg.BlockedIDs[0] != "b" || cfg.Homes[0] != "h" || cfg.Servers[0].ID != "s" || cfg.Joined["chat"] != "s" {
		t.Fatal("CloneConfig aliases the source")
	}
	now := time.Now()
	if !HeldRecently(now.Add(-time.Hour), time.Time{}, now, 24*time.Hour) {
		t.Fatal("recent write was not held")
	}
	if HeldRecently(now.Add(-48*time.Hour), now.Add(-47*time.Hour), now, 24*time.Hour) {
		t.Fatal("old activity was considered held")
	}
	if !TurnStalled(now.Add(-time.Hour), now.Add(-2*time.Hour), time.Time{}, now, 30*time.Minute) {
		t.Fatal("stalled turn was not detected")
	}
	if TurnStalled(time.Time{}, time.Time{}, time.Time{}, now, time.Minute) {
		t.Fatal("zero activity must not look stalled")
	}
}

func TestCodexHomeTag(t *testing.T) {
	a := CodexHomeTag("/tmp/codex-a")
	b := CodexHomeTag("/tmp/codex-b")
	if len(a) != 12 || a == b || CodexHomeTag("/tmp/codex-a") != a {
		t.Fatalf("CodexHomeTag unexpected: a=%q b=%q", a, b)
	}
}

func TestSourceIDDistinguishesHomesSharingThread(t *testing.T) {
	thread := "11111111-1111-4111-8111-111111111111"
	first := SourceID("/home/a", thread, "")
	second := SourceID("/home/b", thread, "")
	if first == thread || second == thread || first == second {
		t.Fatalf("same thread id in two homes collapsed: %q %q", first, second)
	}
	if got := SourceID("/home/a", thread, "/home/a"); got != thread {
		t.Fatalf("legacy home keeps the raw id: %q", got)
	}
}
