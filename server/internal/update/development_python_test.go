//go:build !windows

package update

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/testhome"
)

func TestMain(m *testing.M) {
	testhome.ClearGit()
	os.Exit(m.Run())
}

// fakePython writes an interpreter stand-in that answers the version probe
// with the given exit status.
func fakePython(t *testing.T, dir, name string, status int) string {
	t.Helper()
	path := filepath.Join(dir, name)
	script := "#!/bin/sh\nexit " + map[int]string{0: "0", 1: "1"}[status] + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDevelopmentPythonSkipsAnOldPython3(t *testing.T) {
	dir := t.TempDir()
	fakePython(t, dir, "python3", 1) // too old: the probe fails
	want := fakePython(t, dir, "python3.12", 0)
	fakePython(t, dir, "python3.11", 0)
	t.Setenv("PATH", dir)
	got, err := developmentPython(context.Background())
	if err != nil || got != want {
		t.Fatalf("developmentPython() = %q, %v; want %q", got, err, want)
	}
}

func TestDevelopmentPythonPrefersAWorkingPython3(t *testing.T) {
	dir := t.TempDir()
	want := fakePython(t, dir, "python3", 0)
	fakePython(t, dir, "python3.13", 0)
	t.Setenv("PATH", dir)
	got, err := developmentPython(context.Background())
	if err != nil || got != want {
		t.Fatalf("developmentPython() = %q, %v; want %q", got, err, want)
	}
}

func TestDevelopmentPythonNamesTheRequirement(t *testing.T) {
	dir := t.TempDir()
	fakePython(t, dir, "python3", 1)
	t.Setenv("PATH", dir)
	_, err := developmentPython(context.Background())
	var m *i18n.Message
	if !errors.As(err, &m) || m.Key != "hub-selfupdate.err_development_python" {
		t.Fatalf("developmentPython() error = %v; want err_development_python", err)
	}
}

func TestDevelopmentRequestLogsAMissingPython(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	dir := t.TempDir()
	var out struct{}
	err := DevelopmentRequest(context.Background(), &DevelopmentConfig{}, dir, "resolve", nil, &out, nil, nil)
	var m *i18n.Message
	if !errors.As(err, &m) || m.Key != "hub-selfupdate.err_development_python" {
		t.Fatalf("DevelopmentRequest() error = %v; want err_development_python", err)
	}
	log, _ := os.ReadFile(filepath.Join(dir, "resolve.log"))
	if len(log) == 0 {
		t.Fatal("resolve.log does not say why the helper did not start")
	}
}

func TestDevelopmentResolveFetchesOnlyPinnedCommit(t *testing.T) {
	python, err := developmentPython(t.Context())
	if err != nil {
		t.Skip("development helper needs Python 3.11 or later")
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("development resolve needs Git")
	}
	git := func(dir, input string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), gitPath, args...)
		cmd.Dir = dir
		cmd.Stdin = strings.NewReader(input)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, stderr.String())
		}
		return strings.TrimSpace(string(out))
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	t.Setenv("GIT_DEFAULT_HASH", "sha1")
	t.Setenv("GIT_AUTHOR_NAME", "Fixture")
	t.Setenv("GIT_AUTHOR_EMAIL", "me@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Fixture")
	t.Setenv("GIT_COMMITTER_EMAIL", "me@example.com")
	t.Setenv("GIT_AUTHOR_DATE", "2026-01-01T00:00:00Z")
	t.Setenv("GIT_COMMITTER_DATE", "2026-01-01T01:00:00Z")
	remote := t.TempDir()
	git(remote, "", "init", "--quiet", "--bare", "--initial-branch=main")
	git(remote, "", "config", "uploadpack.allowFilter", "true")
	git(remote, "", "config", "uploadpack.allowAnySHA1InWant", "true")
	blob := git(remote, "fixture\n", "hash-object", "-w", "--stdin")
	tree := git(remote, "100644 blob "+blob+"\tfile.txt\n", "mktree")
	parent := git(remote, "", "commit-tree", tree, "-m", "parent")
	const pinnedDate = "2026-01-02T03:04:05+05:30"
	t.Setenv("GIT_COMMITTER_DATE", pinnedDate)
	pinned := git(remote, "", "commit-tree", tree, "-p", parent, "-m", "pinned")
	t.Setenv("GIT_COMMITTER_DATE", "2026-01-03T04:00:00Z")
	later := git(remote, "", "commit-tree", tree, "-p", pinned, "-m", "later")
	git(remote, "", "update-ref", "refs/heads/main", pinned)

	// Use file transport so the fixture exercises upload-pack and its filters.
	remoteURL := (&url.URL{Scheme: "file", Path: remote}).String()
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url."+remoteURL+".insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", "https://github.com/nwverse/persona.git")
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FIXTURE_GIT", gitPath)
	t.Setenv("FIXTURE_REMOTE", remote)
	t.Setenv("FIXTURE_LATER_COMMIT", later)
	// Advance main after it has been advertised and before resolve can fetch.
	const gitWrapper = `#!/bin/sh
set -eu
if [ "$1" = ls-remote ]; then
    "$FIXTURE_GIT" "$@"
    exec "$FIXTURE_GIT" -C "$FIXTURE_REMOTE" update-ref refs/heads/main "$FIXTURE_LATER_COMMIT"
fi
exec "$FIXTURE_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(gitWrapper), 0o700); err != nil {
		t.Fatal(err)
	}

	// Run the embedded helper directly so metadata survives for inspection.
	work := t.TempDir()
	result := filepath.Join(work, "result.json")
	request, err := json.Marshal(map[string]string{"operation": "resolve", "work": work, "result": result})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-c", developmentHelper)
	cmd.Stdin = bytes.NewReader(request)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("resolve failed: %v\n%s", err, out)
	}
	var got DevelopmentCandidate
	if ok, err := Load(result, &got); !ok || err != nil {
		t.Fatalf("read resolve result: found %v, error %v", ok, err)
	}
	if want := (DevelopmentCandidate{Branch: "main", Commit: pinned, UpdatedAt: pinnedDate}); got != want {
		t.Fatalf("resolve = %+v, want %+v", got, want)
	}
	if gotHead := git(remote, "", "rev-parse", "refs/heads/main"); gotHead != later {
		t.Fatalf("remote main = %s, want later commit %s", gotHead, later)
	}
	// The protocol pre-read probes one path, so it may lazily load the trees on
	// the lookup path; it must never pull the fixture's unrelated file blob.
	objects := git(filepath.Join(work, "metadata"), "", "cat-file", "--batch-all-objects", "--batch-check=%(objecttype) %(objectname)")
	var hasPinnedCommit bool
	for _, line := range strings.Split(objects, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		switch fields[0] {
		case "commit":
			if fields[1] == pinned {
				hasPinnedCommit = true
			}
		case "tree":
			// Lookup-path trees are the only objects the single path probe adds.
		default:
			t.Fatalf("resolve fetched an unexpected %s object: %q", fields[0], line)
		}
	}
	if !hasPinnedCommit {
		t.Fatalf("metadata store %q does not contain the pinned commit %s", objects, pinned)
	}
}
