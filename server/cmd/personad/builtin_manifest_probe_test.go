package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// TestBuiltinManifestProbeAnswersWithoutServe closes the P2 left by PR #36439
// (Tracking #36339, PR-C2a Commit 1): every standard built-in subcommand that
// registers an embedded manifest must answer `personad <name> manifest` from
// the registered bytes and exit 0, without handing the argument to a runner
// whose Run only calls ext.Serve. mail, github, cache-monitor and imessage do
// not inspect os.Args for the probe, so the old argv-normalization path put
// them into the stdio loop (blocking on an open stdin pipe, or exiting non-zero
// on EOF) instead of printing the manifest.
//
// The child re-executes this test binary (same harness as
// recording_manifest_dispatch_test.go) with the marker naming the subcommand
// and calls main() directly. stdin stays an open pipe for the whole run: a
// runner that wrongly enters ext.Serve blocks on it and the deadline fails the
// case instead of hanging the suite.
func TestBuiltinManifestProbeAnswersWithoutServe(t *testing.T) {
	if name := os.Getenv("PERSONAD_C2A_MANIFEST_PROBE_CHILD"); name != "" {
		os.Args = []string{"personad", name, "manifest"}
		main()
		os.Exit(0)
	}

	names := []string{"mail", "github", "cache-monitor", "imessage", "recording"}
	manifests := map[string][]byte{}
	for _, desc := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		if len(desc.Manifest) > 0 {
			manifests[desc.Subcommand] = desc.Manifest
		}
	}
	for _, name := range names {
		manifest, ok := manifests[name]
		if !ok {
			t.Skipf("standard extension %q is not registered in this build", name)
		}
		want := append(append([]byte(nil), manifest...), '\n')
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()

			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestBuiltinManifestProbeAnswersWithoutServe$")
			cmd.Env = append(os.Environ(),
				"PERSONAD_C2A_MANIFEST_PROBE_CHILD="+name,
				"HOME="+home,
				"PERSONA_HOME="+filepath.Join(home, ".persona"),
			)
			stdinR, stdinW, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer stdinR.Close()
			cmd.Stdin = stdinR
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr

			runErr := cmd.Run()
			_ = stdinW.Close()
			if ctx.Err() != nil {
				t.Fatalf("personad %s manifest blocked instead of answering:\nstderr:\n%s", name, stderr.String())
			}
			if runErr != nil {
				t.Fatalf("personad %s manifest failed: %v\nstderr:\n%s", name, runErr, stderr.String())
			}
			if !bytes.Equal(stdout.Bytes(), want) {
				t.Fatalf("personad %s manifest bytes differ from the registered probe:\n got %q\nwant %q",
					name, stdout.Bytes(), want)
			}
		})
	}
}
