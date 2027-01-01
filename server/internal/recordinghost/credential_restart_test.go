package recordinghost

import (
	"context"
	"encoding/json"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extension/serve"
)

// serveCredentialChildForTest is the PERSONA_TEST_PLUGIN=credential child: a program that tells its token and can crash.
func serveCredentialChildForTest() {
	_ = serve.Serve(context.Background(), os.Stdin, os.Stdout, serve.Program{ID: moduleID, Version: "1.0.0",
		Namespaces: map[string]serve.Handler{"test": func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == "crash" {
				os.Exit(3)
			}
			return os.Getenv(captureTokenEnv), nil
		}}})
}

// procHost is a host with one real supervised process.
type procHost struct {
	fakeHost
	proc atomic.Pointer[host.Proc]
}

func (h *procHost) Instance(string) host.Instance { return h }

func (h *procHost) Program() host.Program {
	if proc := h.proc.Load(); proc != nil {
		return proc
	}
	return nil
}

// A program that crashes comes back as another run: it gets a new token, and nobody can read one as the old run.
func TestCredentialRebindsAfterTheProgramCrashes(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	instances := &procHost{fakeHost: fakeHost{pkg: recordingPackage(t, extension.SourceBuiltin)}}
	svc := New(moduleID, shortTempDir(t), WithInstances(instances), WithLogf(t.Logf))
	spec := host.Spec{ID: moduleID, Name: moduleID, Command: self, RPC: true, Startup: true, Env: []string{"PERSONA_TEST_PLUGIN=credential"},
		Init: func(context.Context) (extension.InitializeParams, error) {
			return extension.InitializeParams{Extension: extension.ExtensionInfo{ID: moduleID, Version: "1.0.0"}}, nil
		}}
	svc.BindRun(moduleID, &spec)
	restartFirst := host.RestartFirst
	host.RestartFirst = 50 * time.Millisecond // how long the crash waits is not what is tested
	t.Cleanup(func() { host.RestartFirst = restartFirst })
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	proc := host.Start(ctx, spec)
	defer proc.Stop()
	instances.proc.Store(proc)

	// run waits for a run after the given generation and checks that the host serves the token its program holds.
	run := func(after uint64) (generation uint64, held string) {
		t.Helper()
		for {
			changed := proc.Changes()
			if generation = proc.Generation(); generation != 0 && generation != after {
				if err := proc.Call(ctx, "test.token", nil, &held); err != nil {
					t.Fatal(err)
				}
				if _, token, ok := svc.runCredential(moduleID, generation); !ok || token == "" || token != held {
					t.Fatalf("generation %d: the host serves token %q (%v), its program holds %q", generation, token, ok, held)
				}
				return generation, held
			}
			select {
			case <-ctx.Done():
				state, text := proc.Status()
				t.Fatalf("no run after generation %d: %s %s", after, state, text)
			case <-changed:
			}
		}
	}
	first, old := run(0)
	if err := proc.Call(ctx, "test.crash", nil, nil); err == nil {
		t.Fatal("the program did not crash")
	}
	second, current := run(first)
	if current == old {
		t.Error("the new run kept the crashed run's token")
	}
	if _, _, ok := svc.runCredential(moduleID, first); ok {
		t.Errorf("generation %d still reads a token while %d runs", first, second)
	}
}
