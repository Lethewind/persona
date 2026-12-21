package agyinput_test

// Migrated from server/internal/node/agyinput_test.go (#33387, W10-1c2).
// These pin the pure prompt/log reading rules owned by agentexec/agy/agyinput;
// assertions are preserved verbatim and only root symbols resolve to the
// exported domain API. The sign-in fixture constant is copied here under the
// migIn prefix because the node root suite still shares it with its C-class
// integration tests.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/agy/agyinput"
)

// migInAgyTestSignIn is the output of a sign-in that waits for the code it asks for, as agy's pseudo-terminal writes it: CRLF line ends,
// the prompt last with no newline after it.
const migInAgyTestSignIn = "\r\nTo sign in, visit this URL in any browser:\r\n\r\n  https://auth.example.com/authorize?client=demo\r\n\r\n" +
	"After approving, the page shows a code.\r\nEnter the authorization code: "

func TestLoopbackAddress(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:5387": true, "localhost:5387": true, "[::1]:5387": true, "127.0.0.2:80": true,
		"192.0.2.10:5387": false, "ls.example.com:80": false, "127.0.0.1": false, "127.0.0.1:0": false, "localhost:x": false,
	} {
		if got := agyinput.LoopbackAddress(addr); got != want {
			t.Errorf("loopbackAddress(%q) = %v, want %v", addr, got, want)
		}
	}
}

func TestAgyInputShortReadAt(t *testing.T) {
	const (
		conv = "11111111-2222-4333-8444-555555555555"
		task = "task-7"
	)
	step := fmt.Sprintf(`{"content":"task id: %s/%s\nTask Description: Run migrations\n"}`, conv, task)
	if got := agyinput.TaskCommandAt(bytes.NewReader([]byte(step)), int64(len(step)+32), conv, task); got != "Run migrations" {
		t.Fatalf("agyTaskCommandAt(short ReadAt) = %q, want %q", got, "Run migrations")
	}

	logPath := filepath.Join(t.TempDir(), "task.log")
	if err := os.WriteFile(logPath, []byte(migInAgyTestSignIn), 0o600); err != nil {
		t.Fatal(err)
	}
	prompt, _, _, ok := agyinput.LogPrompt(logPath, int64(len(migInAgyTestSignIn)+32))
	if !ok || prompt != "Enter the authorization code:" {
		t.Fatalf("agyLogPrompt(short ReadAt) = (%q, ok=%v), want (%q, true)", prompt, ok, "Enter the authorization code:")
	}
}
