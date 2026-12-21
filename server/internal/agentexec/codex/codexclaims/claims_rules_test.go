package codexclaims_test

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexclaims"
	"github.com/nwverse/persona/server/internal/localpath"
)

// realPath mirrors the node adapter's longest-existing-ancestor resolution so
// the endpoint canonicalization cases see the same symlink behavior.
func realPath(p string) string {
	return localpath.ResolveExisting(p, filepath.EvalSymlinks)
}

func TestCanonicalCodexEndpoint(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "run")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "app.sock")
	if err := os.WriteFile(sock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "alias.sock")
	if err := os.Symlink(sock, alias); err != nil {
		t.Skip("no symlinks here:", err)
	}
	real := realPath(sock)
	for _, c := range []struct{ in, want string }{
		{"unix://" + sock, "unix://" + real},
		{"unix://" + alias, "unix://" + real},
		{"unix://~/run/app.sock", "unix://" + real},
		{"unix://" + filepath.Join(dir, "later.sock"), "unix://" + filepath.Join(filepath.Dir(real), "later.sock")},
		{"unix://run/app.sock", ""},
		{"ws://127.0.0.1:4500", "ws://127.0.0.1:4500"},
		{"ws://127.0.0.1:4500/", "ws://127.0.0.1:4500"},
		{"ws://[::1]:4500", "ws://[::1]:4500"},
		{"ws://localhost:4500", ""},
		{"ws://127.0.0.1", ""},
		{"ws://127.0.0.1:4500/rpc", ""},
		{"ws://me@127.0.0.1:4500", ""},
		{"ws://127.0.0.1:4500/?token=x", ""},
		{"wss://127.0.0.1:4500", ""},
		{"http://127.0.0.1:4500", ""},
		{"", ""},
	} {
		if got := codexclaims.CanonicalEndpoint(c.in, base, realPath); got != c.want {
			t.Errorf("canonicalCodexEndpoint(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestCleanCodexClaims(t *testing.T) {
	long := strings.Repeat("x", codexclaims.MaxText+1)
	got := codexclaims.Clean([]codexclaims.Claim{{Home: " /a "}, {}, {Home: " "}, {Home: "/a"}, {Endpoint: long}, {Home: "/b", Endpoint: " unix:///s "}})
	want := []codexclaims.Claim{{Home: "/a"}, {Home: "/b", Endpoint: "unix:///s"}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	var many []codexclaims.Claim
	for i := range codexclaims.MaxClaims + 4 {
		many = append(many, codexclaims.Claim{Home: "/h" + strconv.Itoa(i)})
	}
	if got := codexclaims.Clean(many); len(got) != codexclaims.MaxClaims || got[0].Home != "/h0" {
		t.Fatalf("got %d claims, first %+v", len(got), got[0])
	}
	if codexclaims.Clean([]codexclaims.Claim{{}}) != nil {
		t.Fatal("claims that name nothing were kept")
	}
}
