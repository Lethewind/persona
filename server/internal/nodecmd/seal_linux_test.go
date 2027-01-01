package nodecmd

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/osproc/osproctest"
)

// runNodeCmdTestChild lets the test binary be the node of TestNodeSealsInherited (nodeEntryEnv) and the commands of
// TestNodeCapsProcs (procsEntryEnv).
func runNodeCmdTestChild() (int, bool) {
	if arg := os.Getenv(nodeEntryEnv); arg != "" {
		return nodeEntry(arg), true
	}
	if args := os.Getenv(procsEntryEnv); args != "" {
		return procsEntry(args), true
	}
	return 0, false
}

// nodeEntryEnv runs the test binary as `node <value>` (--stdio, --attach), or, with "hold", as a process that only
// holds what it was handed until stdin closes.
const nodeEntryEnv = "PERSONA_TEST_NODE_ENTRY"

func nodeEntry(arg string) int {
	if arg == "hold" {
		fmt.Println("holding") // all it does before stdin closes is done
		_, _ = io.Copy(io.Discard, os.Stdin)
		return 0
	}
	if _, err := Run(context.Background(), func() {}, []string{"node", arg}, Build{Version: "test"}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// TestNodeSealsInherited: the node on stdin / stdout and the resident node, started holding an inheritable listening
// socket as an older hub's reaches them through a manager, make it close-on-exec while they run, so none of the agents
// and programs they start gets it. The control, a process that does not seal, keeps it inheritable.
func TestNodeSealsInherited(t *testing.T) {
	command := func(t *testing.T, arg string) *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = osproctest.HomeEnv(t, nodeEntryEnv+"="+arg)
		cmd.Stderr = os.Stderr
		return cmd
	}
	cmd := command(t, "hold")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	control := osproctest.StartHolding(t, cmd)
	if line, err := bufio.NewReader(stdout).ReadString('\n'); line != "holding\n" {
		t.Fatalf("the control said %q, %v", line, err)
	}
	for _, arg := range []string{"--stdio", "--attach"} {
		t.Run(arg, func(t *testing.T) {
			if err := osproctest.StartHolding(t, command(t, arg)).WaitSealed(20 * time.Second); err != nil {
				t.Fatalf("node %s: %v", arg, err)
			}
		})
	}
	// Last: by now the control has run for longer than either node took to start and seal.
	t.Run("control", func(t *testing.T) {
		if sealed, err := control.CloseOnExec(); err != nil || sealed || !control.Running() {
			t.Fatalf("a process that does not seal: sealed %v (%v), running %v; want it holding the socket inheritable",
				sealed, err, control.Running())
		}
	})
}
