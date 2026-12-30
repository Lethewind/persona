//go:build !windows

package machinesexec

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A command in the script that reads its standard input gets end of file, never the script's own remaining lines: those
// steps would be skipped and the run still recorded as completed with exit code 0.
func TestScheduledScriptCommandReadingStdinLeavesTheScriptAlone(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// The padding puts the last step past what a shell reads ahead at once.
	padding := strings.Repeat("# a comment line that only takes up room\n", 1200)
	for _, tc := range []struct{ name, reader string }{
		{"cat", "cat >/dev/null\n"},
		{"read loop", "while read -r line; do :; done\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := proto.ScheduledScript{
				MachineID: "node", Interpreter: "/bin/sh", Directory: dir,
				Args:           []string{"-x", "second arg"},
				Source:         tc.reader + padding + "printf '%s|%s|%s' \"$#\" \"$1\" \"$2\"\n",
				TimeoutSeconds: 20, Output: proto.ScriptJSON,
			}
			got, err := runScheduledScript(t.Context(), "node", script)
			if err != nil || !got.Completed || got.ExitCode == nil || *got.ExitCode != 0 {
				t.Fatalf("run: got=%+v err=%v", got, err)
			}
			if want := "2|-x|second arg"; string(got.Stdout) != want {
				t.Fatalf("the last step printed %q, want %q", got.Stdout, want)
			}
		})
	}
}

// A script that ends before its source does leaves nobody waiting to write the rest.
func TestScheduledScriptExitsBeforeItsSourceEnds(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	script := proto.ScheduledScript{
		MachineID: "node", Interpreter: "/bin/sh", Directory: dir,
		Source:         "exit 3\n" + strings.Repeat("# rest\n", 9000),
		TimeoutSeconds: 20, Output: proto.ScriptExitOnly,
	}
	got, err := runScheduledScript(t.Context(), "node", script)
	if err != nil || !got.Completed || got.ExitCode == nil || *got.ExitCode != 3 {
		t.Fatalf("run: got=%+v err=%v", got, err)
	}
}
