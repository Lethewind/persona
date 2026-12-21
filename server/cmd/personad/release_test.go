package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/upgrade"
)

func TestReleaseManifestRefusesMinAppOverride(t *testing.T) {
	err := runRelease([]string{"manifest", "--min-app", "50"})
	if err == nil || !strings.Contains(err.Error(), "min-app") {
		t.Fatalf("--min-app is still accepted: %v", err)
	}
}

// release manifest no longer takes --min-node: it wrote a key nothing read, so a release could ask for a node order
// that never happened (docs/operations/hub-update.md, #3226).
func TestReleaseManifestHasNoMinNodeFlag(t *testing.T) {
	err := runRelease([]string{"manifest", "--min-node", "209901010000"})
	if err == nil || !strings.Contains(err.Error(), "min-node") {
		t.Fatalf("--min-node is still accepted: %v", err)
	}
}

// A served latest.json that is there but cannot be read fails check-next instead of counting as nothing served: a
// nil manifest passes the check whatever the build and commit, and publish.sh would publish an older build.
func TestReleaseCheckNextUnreadableServed(t *testing.T) {
	served := t.TempDir() // a directory: reading it fails
	err := runRelease([]string{"check-next", served, "--build", "209901010000", "--commit", "abc"})
	if err == nil || !strings.Contains(err.Error(), served) {
		t.Fatalf("want an error naming %s, got %v", served, err)
	}
	var ue usageError
	if errors.As(err, &ue) {
		t.Fatalf("a read failure reported as a usage mistake: %v", err)
	}
}

// Nothing served yet, a missing file or the empty one publish.sh writes when the fetch fails, still passes.
func TestReleaseCheckNextNothingServed(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "served.json")
	if err := os.WriteFile(empty, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, served := range []string{filepath.Join(dir, "missing.json"), empty} {
		if err := runRelease([]string{"check-next", served, "--build", "209901010000", "--commit", "abc"}); err != nil {
			t.Fatalf("%s: %v", served, err)
		}
	}
}

func TestReleaseCheckNextRequiresServedPathAndFlags(t *testing.T) {
	served := filepath.Join(t.TempDir(), "missing.json")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"check-next", "--manifest=served.json", "--build", "202001010000", "--commit", "abc"}, "usage: personad release check-next <served latest.json> --build N --commit C"},
		{[]string{"check-next", "--commit=abc", "--build", "202001010000"}, "usage: personad release check-next <served latest.json> --build N --commit C"},
		{[]string{"check-next", served, "--commit", "abc"}, "--build"},
		{[]string{"check-next", served, "--build", "209901010000"}, "--commit"},
	} {
		var ue usageError
		if err := runRelease(tc.args); !errors.As(err, &ue) || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%v: want usageError containing %q, got %v", tc.args, tc.want, err)
		}
	}
}

// An argument left after the flags is a usage mistake: flag parsing stops there and would drop the flags after it.
func TestReleaseRefusesStrayArguments(t *testing.T) {
	served := filepath.Join(t.TempDir(), "missing.json")
	for _, args := range [][]string{
		{"check-next", served, "--build", "209901010000", "extra", "--commit", "abc"},
		{"manifest", "--dir", "d", "--out", "o", "--build", "209901010000", "extra"},
	} {
		var ue usageError
		if err := runRelease(args); !errors.As(err, &ue) || !strings.Contains(err.Error(), `"extra"`) {
			t.Fatalf("%v: want a usage error naming the argument, got %v", args, err)
		}
	}
}

// manifest without --dir, --build, --commit or --out is a usage mistake naming the flag, before anything is read or written.
func TestReleaseManifestNeedsDirAndOut(t *testing.T) {
	served := filepath.Join(t.TempDir(), "missing.json")
	for _, tc := range []struct {
		args []string
		flag string
	}{
		{[]string{"manifest", "--out", "o", "--build", "209901010000", "--commit", "abc"}, "--dir"},
		{[]string{"manifest", "--dir", "d", "--build", "209901010000", "--commit", "abc"}, "--out"},
		{[]string{"manifest", "--dir", "d", "--out", "o", "--commit", "abc"}, "--build"},
		{[]string{"manifest", "--dir", "d", "--out", "o", "--build", "209901010000"}, "--commit"},
		{[]string{"manifest", "--dir", "d", "--out", "o", "--build", "209901010000", "--commit=--all"}, "--commit"},
		{[]string{"check-next", served, "--build", "209901010000", "--commit=--all"}, "--commit"},
	} {
		var ue usageError
		if err := runRelease(tc.args); !errors.As(err, &ue) || !strings.Contains(err.Error(), tc.flag) {
			t.Fatalf("%v: want a usage error naming %s, got %v", tc.args, tc.flag, err)
		}
	}
	for _, args := range [][]string{{"help", "extra"}, {"-h", "extra"}, {"--help", "extra"}} {
		var ue usageError
		if err := runRelease(args); !errors.As(err, &ue) {
			t.Fatalf("release %v: want usageError, got %v", args, err)
		}
	}
}

func releaseFixture(t *testing.T, version string) (string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the binary is a shell script")
	}
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	commit, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Skip("not in a git checkout:", err)
	}
	dir := t.TempDir()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	fmt.Fprintf(zw, "#!/bin/sh\necho %s\necho 'channel release, build 202611170910'\n", version)
	zw.Close()
	if err := os.WriteFile(filepath.Join(dir, "personad-"+runtime.GOOS+"-"+runtime.GOARCH+".gz"), buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, strings.TrimSpace(string(commit))
}

func TestReleaseManifestBetaChannel(t *testing.T) {
	dir, commit := releaseFixture(t, "0.7.0-beta.1")
	out := filepath.Join(dir, "latest.json")
	if err := runRelease([]string{"manifest", "--dir", dir, "--version", "0.7.0-beta.1", "--build", "202611170910",
		"--commit", commit, "--channel", "beta", "--out", out}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(out)
	if err != nil || !strings.Contains(string(body), `"channel": "beta"`) {
		t.Fatalf("beta manifest: %s, %v", body, err)
	}
	if err := runRelease([]string{"verify", "--dir", dir, "--manifest", out}); err != nil {
		t.Fatal(err)
	}
	t.Run("compiled compatibility", func(t *testing.T) {
		checkReleaseCompatibility(t, dir, out, body)
	})
}

func checkReleaseCompatibility(t *testing.T, dir, out string, body []byte) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]int{"protocol": proto.Protocol, "min_app_build": proto.MinAppBuild, "min_client_protocol": proto.MinClientProtocol} {
		if string(fields[key]) != fmt.Sprint(want) {
			t.Errorf("%s = %s, want %d", key, fields[key], want)
		}
	}
	declaration, err := upgrade.PublishedHubPolicy()
	var compact bytes.Buffer
	if err != nil || json.Compact(&compact, fields["hub_preflight"]) != nil || !bytes.Equal(compact.Bytes(), declaration) {
		t.Fatalf("release declaration %s, want %s: %v", fields["hub_preflight"], declaration, err)
	}
	for _, test := range []struct{ key, value string }{
		{"protocol", fmt.Sprint(proto.Protocol + 1)}, {"min_app_build", fmt.Sprint(proto.MinAppBuild + 1)},
		{"min_client_protocol", fmt.Sprint(proto.MinClientProtocol + 1)},
		{"hub_preflight", fmt.Sprintf(`{"format":1,"client":{"min_client_protocol":%d}}`, proto.MinClientProtocol+1)},
		{"hub_preflight", `{}`}, {"hub_preflight", ""}, {"protocol", ""}, {"min_app_build", ""}, {"min_client_protocol", ""},
	} {
		original := fields[test.key]
		if test.value == "" {
			delete(fields, test.key)
		} else {
			fields[test.key] = json.RawMessage(test.value)
		}
		changed, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(out, changed, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := runRelease([]string{"verify", "--dir", dir}); err == nil {
			t.Errorf("verify accepted %s = %q", test.key, test.value)
		}
		fields[test.key] = original
	}
}

// release manifest refuses downloads of another build than the one it is told, and writes nothing: v0.2.1's
// latest.json said build 202611110749 over binaries of 202611110745, and every hub refused it after downloading
// (#4522). release verify checks a written latest.json the same way, as publish.sh does before uploading.
func TestReleaseManifestAndVerifyRefuseAnotherBuild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the binary is a shell script")
	}
	commit, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		t.Skip("not in a git checkout:", err)
	}
	dir := t.TempDir()
	writeBinary := func(build string) {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		fmt.Fprintf(zw, "#!/bin/sh\necho 0.2.1\necho 'channel release, build %s'\n", build)
		zw.Close()
		if err := os.WriteFile(filepath.Join(dir, "personad-"+runtime.GOOS+"-"+runtime.GOARCH+".gz"), buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(dir, "latest.json")
	manifest := func(build string) error {
		return runRelease([]string{"manifest", "--dir", dir, "--version", "0.2.1", "--build", build,
			"--commit", strings.TrimSpace(string(commit)), "--out", out})
	}
	writeBinary("202611110745")
	if err := manifest("202611110749"); err == nil || !strings.Contains(err.Error(), "another build") {
		t.Fatalf("a manifest over another build's binary: %v", err)
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("latest.json written anyway: %v", err)
	}
	writeBinary("202611110749")
	if err := manifest("202611110749"); err != nil {
		t.Fatal(err)
	}
	if err := runRelease([]string{"verify", "--dir", dir}); err != nil {
		t.Fatalf("the manifest it wrote: %v", err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, bytes.Replace(b, []byte("202611110749"), []byte("202611110750"), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runRelease([]string{"verify", "--dir", dir, "--manifest", out}); err == nil || !strings.Contains(err.Error(), "another build") {
		t.Fatalf("a latest.json edited to another build: %v", err)
	}
	var ue usageError
	if err := runRelease([]string{"verify"}); !errors.As(err, &ue) || !strings.Contains(err.Error(), "--dir") {
		t.Fatalf("verify without --dir: %v", err)
	}
}

func TestReleaseWithPlan(t *testing.T) {
	dir, commit := releaseFixture(t, "0.21.0")
	planDir := t.TempDir()
	plan := filepath.Join(planDir, "release-plan.json")
	previous, err := os.ReadFile("../../internal/upgrade/testdata/release-policy.json")
	if err != nil {
		t.Fatal(err)
	}
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	baseline := filepath.Join(planDir, "previous.json")
	write(baseline, previous)
	raw := fmt.Sprintf(`{
		"schema":1, "version":"0.21.0", "channel":"release", "tag":"v0.21.0",
		"commit":"%s","build":202611170910,"bridge":"required",
		"previous_stable":{"tag":"v0.20.0","commit":"%s","policy":"previous.json","sha256":"%x"}
	}`, commit, strings.Repeat("a", 40), sha256.Sum256(previous))
	write(plan, []byte(raw))
	out := filepath.Join(dir, "latest.json")
	manifest := []string{"manifest", "--dir", dir, "--plan", plan, "--build", "202611170910", "--commit", commit, "--out", out, "--notes", "Saved trips."}
	verify := []string{"verify", "--dir", dir, "--plan", plan}
	for _, args := range [][]string{{"--channel", "beta"}, {"--version", "0.9.0"}, {"--notes", "vX.Y.Z"}, {"--plan", ""}} {
		if err := runRelease(append(manifest, args...)); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid plan wrote manifest: %v", err)
	}
	if err := runRelease(manifest); err != nil {
		t.Fatal(err)
	}
	if err := runRelease(verify); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	notes, _ := fields["notes"].(string)
	if fields["version"] != "0.21.0" || fields["channel"] != "release" || !strings.HasPrefix(notes, "Using a version older than v0.20.0?") || !strings.HasSuffix(notes, "\n\nSaved trips.") {
		t.Fatalf("unexpected planned release %s", body)
	}
	for key, bad := range map[string]any{"version": "0.9.0", "channel": "beta", "notes": "Saved trips.", "build": 202611170911, "commit": strings.Repeat("b", 40)} {
		original := fields[key]
		fields[key] = bad
		modified, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		write(out, modified)
		if err := runRelease(verify); err == nil {
			t.Errorf("verified incorrect %s", key)
		}
		fields[key] = original
	}
	write(out, body)
	for _, tc := range []struct{ old, replacement string }{
		{"previous_stable", "absent"}, {"v0.20.0", "v0.20.0-beta.1"}, {"v0.20.0", "v0.21.0"}, {strings.Repeat("a", 40), "short"},
		{"previous.json", "missing.json"}, {"required", "self"}, {"v0.21.0", "v0.22.0"},
	} {
		write(plan, []byte(strings.Replace(raw, tc.old, tc.replacement, 1)))
		if err := runRelease(verify); err == nil {
			t.Errorf("accepted %s changed to %s", tc.old, tc.replacement)
		}
	}
	write(plan, []byte(raw))
	write(baseline, append(previous, '\n'))
	if err := runRelease(verify); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("changed baseline: %v", err)
	}
	write(baseline, previous)
	write(filepath.Join(dir, "personad-"+runtime.GOOS+"-"+runtime.GOARCH+".gz"), []byte("changed"))
	if err := runRelease(verify); err == nil {
		t.Fatal("verified corrupted download")
	}
}

func TestReleaseBetaPlanSuppliesChannel(t *testing.T) {
	dir, commit := releaseFixture(t, "0.21.0-beta.1")
	plan := filepath.Join(dir, "release-plan.json")
	if err := os.WriteFile(plan, []byte(`{"schema":1,"version":"0.21.0-beta.1","channel":"beta","bridge":"required"}`), 0600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "latest.json")
	if err := runRelease([]string{"manifest", "--dir", dir, "--out", out, "--build", "202611170910", "--commit", commit, "--plan", plan, "--notes", "New search."}); err != nil {
		t.Fatal(err)
	}
	if err := runRelease([]string{"verify", "--dir", dir, "--plan", plan}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(out)
	if err != nil || !bytes.Contains(body, []byte("New search.")) || !bytes.Contains(body, []byte("older than v0.20.0")) {
		t.Fatalf("beta notes %s: %v", body, err)
	}
}

// policy-check is the no-plan gate the independent build workflows run: the embedded ledger must verify
// against the current snapshot and every verified release must reach HEAD through legal graph edges.
func TestReleasePolicyCheck(t *testing.T) {
	if err := runRelease([]string{"policy-check"}); err != nil {
		t.Fatalf("policy-check: %v", err)
	}
	if err := runRelease([]string{"policy-check", "--json"}); err != nil {
		t.Fatalf("policy-check --json: %v", err)
	}
	var ue usageError
	if err := runRelease([]string{"policy-check", "extra"}); !errors.As(err, &ue) || !strings.Contains(err.Error(), `"extra"`) {
		t.Fatalf("stray argument: want usageError naming extra, got %v", err)
	}
	if err := runRelease([]string{"policy-check", "--bogus"}); err == nil {
		t.Fatal("unknown flag must fail")
	}
}
