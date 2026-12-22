package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

func TestPersonaManagerBuiltinManifestProbe(t *testing.T) {
	if raw := os.Getenv("PERSONA_MANAGER_MANIFEST_PROBE_ARGS"); raw != "" {
		os.Args = append([]string{"persona-manager"}, strings.Split(raw, "\x1f")...)
		main()
		os.Exit(0)
	}

	manifests := map[string][]byte{}
	for _, desc := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		if len(desc.Manifest) > 0 {
			manifests[desc.Subcommand] = desc.Manifest
		}
	}

	names := []string{"mail", "github", "cache-monitor", "imessage", "recording", "volc"}
	tested := 0
	for _, name := range names {
		manifest, ok := manifests[name]
		if !ok {
			continue
		}
		tested++
		want := append(append([]byte(nil), manifest...), '\n')
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()

			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPersonaManagerBuiltinManifestProbe$")
			cmd.Env = append(os.Environ(),
				"PERSONA_MANAGER_MANIFEST_PROBE_ARGS="+name+"\x1fmanifest",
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
				t.Fatalf("persona-manager %s manifest blocked instead of answering:\nstderr:\n%s", name, stderr.String())
			}
			if runErr != nil {
				t.Fatalf("persona-manager %s manifest failed: %v\nstderr:\n%s", name, runErr, stderr.String())
			}
			if stderr.Len() != 0 {
				t.Fatalf("persona-manager %s manifest wrote unexpected stderr: %q", name, stderr.String())
			}
			if !bytes.Equal(stdout.Bytes(), want) {
				t.Fatalf("persona-manager %s manifest output differs from registered manifest:\n got %q\nwant %q",
					name, stdout.Bytes(), want)
			}
		})

		t.Run(name+"/extra_arg_rejected", func(t *testing.T) {
			home := t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()

			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPersonaManagerBuiltinManifestProbe$")
			cmd.Env = append(os.Environ(),
				"PERSONA_MANAGER_MANIFEST_PROBE_ARGS="+name+"\x1fmanifest\x1fextra",
				"HOME="+home,
				"PERSONA_HOME="+filepath.Join(home, ".persona"),
			)
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr

			runErr := cmd.Run()
			ee, ok := runErr.(*exec.ExitError)
			if !ok || ee.ExitCode() != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "persona-manager "+name+" takes no arguments") {
				t.Fatalf("persona-manager %s manifest extra: err=%v stdout=%q stderr=%q, want exit 2",
					name, runErr, stdout.String(), stderr.String())
			}
		})
	}
	if tested == 0 {
		t.Skip("no standard built-in extensions registered in this build")
	}
}
