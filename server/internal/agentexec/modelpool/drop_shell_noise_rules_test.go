package modelpool_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/modelpool"
)

// What the user's shell startup prints is not a launcher repair's output: Ubuntu's sudo hint from the rc file
// (a hub machine with a fresh HOME, #3689) still leaves just the update's own line, and the echoed final "exit"
// is dropped only when it is the last line. Moved verbatim from the node root's launcherrepair_test.go (#33387,
// W10-1b5): the assertions and the fixture are unchanged, only the qualifier and package changed.
func TestDropShellStartupNoise(t *testing.T) {
	out := "bash: cannot set terminal process group (-1): Inappropriate ioctl for device\n" +
		"bash: no job control in this shell\n" +
		"/usr/bin/bash: no job control in this shell\r\n" +
		"To run a command as administrator (user \"root\"), use \"sudo <command>\".\n" +
		"See \"man sudo_root\" for details.\n" +
		"Successfully updated\n" +
		"note: no job control in this shell, said the script\n" +
		"exit\n" +
		"no job control in this shell\n" +
		"exit\n"
	want := "Successfully updated\nnote: no job control in this shell, said the script\nexit\nno job control in this shell"
	if got := modelpool.DropShellStartupNoise(out); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
