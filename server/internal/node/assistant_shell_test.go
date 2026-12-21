//go:build !node_shard || node_assistant

package node

import (
	"bytes"
	"io"
	"log"

	"runtime"
	"strings"
	"testing"
	"time"
)

func TestInteractiveShellIsTheLoginShell(t *testing.T) {
	sh, err := interactiveShell()
	if runtime.GOOS == "windows" {
		if err != nil || windowsShellName(sh) != "pwsh" {
			t.Fatalf("%s %v", sh, err)
		}
		return
	}
	if err != nil || sh != loginShellProgram() {
		t.Fatalf("%s %v", sh, err)
	}
}

func TestAnAssistantThatDoesNotStartSaysWhy(t *testing.T) {
	var buf bytes.Buffer
	logger := log.New(&buf, "", 0)
	const id = "0c000000-0000-4000-8000-000000000021"
	lines := "Welcome\nopen terminal failed: not a terminal\n"
	watchAssistantStderr(logger, &assistantProc{id: id, launcher: "claude", born: time.Now()}, io.NopCloser(strings.NewReader(lines)))
	if out := buf.String(); !strings.Contains(out, "assistant 0c000000: claude exited") || !strings.Contains(out, "Welcome | open terminal failed: not a terminal") {
		t.Fatalf("log: %q", out)
	}

	buf.Reset()
	watchAssistantStderr(logger, &assistantProc{id: id, launcher: "claude", born: time.Now().Add(-time.Hour)}, io.NopCloser(strings.NewReader("bye\nAPI Error: overloaded\n")))
	if out := buf.String(); out != "assistant 0c000000: API Error: overloaded\n" {
		t.Fatalf("log: %q", out)
	}

	buf.Reset()
	watchAssistantStderr(logger, &assistantProc{id: id, launcher: "claude", born: time.Now()}, io.NopCloser(strings.NewReader("")))
	if buf.Len() != 0 {
		t.Fatalf("log: %q", buf.String())
	}
}
