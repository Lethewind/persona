package modelpool

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A process agy left in the background keeps its stdout open. The answer agy printed before it exited is the run's
// soon after the exit, not lost at the request's deadline.
func TestColdRunEndsWithItsProcess(t *testing.T) {
	const role, self = "PERSONA_TEST_COLD_RUN", "-test.run=^TestColdRunEndsWithItsProcess$"
	switch os.Getenv(role) {
	case "background":
		_, _ = io.Copy(io.Discard, os.Stdin) // until the test lets it go
		os.Exit(0)
	case "agy":
		child := exec.Command(os.Args[0], self)
		child.Env = append(os.Environ(), role+"=background")
		child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			os.Exit(3)
		}
		fmt.Println(`{"event":"result","result":{"status":"SUCCESS","response":"hello"}}`)
		os.Exit(0)
	}
	gate, release, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Close()
	defer release.Close()
	// Stands in for the request's deadline: a run that waits for the background process ends only here.
	deadline := time.AfterFunc(15*time.Second, func() { _ = release.Close() })
	defer deadline.Stop()

	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	cmd := exec.CommandContext(ctx, os.Args[0], self)
	cmd.Env = append(os.Environ(), role+"=agy")
	cmd.Stdin = gate
	deps := NewAgyRunDeps(strings.TrimSpace, strings.TrimSpace, func(...string) bool { return false }, errors.New("refused"),
		func(string, error, string) error { return errors.New("not found") })
	ans, _, err := RunAgyModelCommandInDetailed(ctx, cancel, cmd, proto.ModelRunParams{Launcher: "agy"}, "", errors.New("timed out"), deps)
	if !deadline.Stop() {
		t.Fatal("the run lasted until the background process let go of its output")
	}
	if err != nil || ans.Text != "hello" {
		t.Fatalf("answer = %q, %v, want hello", ans.Text, err)
	}
}
