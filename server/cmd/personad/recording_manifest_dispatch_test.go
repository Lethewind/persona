package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	recordingext "github.com/nwverse/persona/server/extensions/recording"
)

// TestRecordingManifestSubcommandParity proves the built-in subcommand form
// `personad recording manifest` goes through the same ext.Main probe as the
// standalone `recording manifest` binary: personad's dispatch normalizes the
// subcommand away before calling recordingext.Run, so the bytes are the
// embedded manifest answered by ext.Main (answeredManifest + one newline).
//
// The child re-executes this test binary (the same harness pattern as
// stray_args_test.go) with a marker env and calls main() directly.
func TestRecordingManifestSubcommandParity(t *testing.T) {
	if os.Getenv("PERSONAD_C1B_RECORDING_MANIFEST_CHILD") == "1" {
		os.Args = []string{"personad", "recording", "manifest"}
		main()
		os.Exit(0)
	}

	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRecordingManifestSubcommandParity$")
	cmd.Env = append(os.Environ(),
		"PERSONAD_C1B_RECORDING_MANIFEST_CHILD=1",
		"HOME="+home,
		"PERSONA_HOME="+filepath.Join(home, ".persona"),
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("personad recording manifest: %v\nstderr:\n%s", err, stderr.String())
	}
	out := stdout.Bytes()
	want := append(append([]byte(nil), recordingext.Manifest...), '\n')
	if !bytes.Equal(out, want) {
		t.Fatalf("personad recording manifest output differs from the ext.Main probe bytes:\n got %q\nwant %q", out, want)
	}
}
