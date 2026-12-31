package assistant

import (
	"bufio"
	"context"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/osproc"
)

func TestResetAssistantPermissionsWaitsForExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell process fixture")
	}
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
			var owner Owner
			var connection sync.Mutex
			var grants larkgate.Always
			const session = "77777777-7777-4777-8777-777777777777"
			cmd := exec.Command("/bin/sh", "-c", "read line")
			cmd.SysProcAttr = osproc.GroupAttr()
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			p := NewProcess(agentexec.ProcessStart{ID: session, Agent: agent, Cmd: cmd, Stdin: stdin}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
			p.WatchedOn(nil, nil, false)
			p.Started()
			owner.Register(session, "", p)
			go func() { _ = cmd.Wait(); p.Ended(); p.ExitHandled() }()
			t.Cleanup(func() { p.Stop() })

			grants.Remember(session, "POST /messages")
			grants.Remember("other", "POST /messages")
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			restart, exited, err := owner.ResetPermissions(ctx, session, true, &connection, &grants, func(string) bool { return false })
			if err != nil || restart || !exited || p.Alive() {
				t.Fatalf("reset returned before exit: restart %v, err %v, alive %v", restart, err, p.Alive())
			}
			if grants.Covers(session, "POST /messages") || !grants.Covers("other", "POST /messages") {
				t.Fatal("reset did not isolate the conversation's cached grants")
			}
			owner.Forget(session, "", owner.Session(session))
			if restart, exited, err := owner.ResetPermissions(ctx, session, true, &connection, &grants, func(string) bool { return false }); err != nil || restart || exited {
				t.Fatalf("reset inactive conversation: %v %v", restart, err)
			}
		})
	}
}

// The launcher can exit on TERM while its child still owns cached rules. The reset must kill
// that child too; a pipe owned by both processes reaches EOF only after the whole group exits.
func TestResetAssistantPermissionsKillsUncooperativeChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix process-group signal fixture")
	}
	var owner Owner
	var connection sync.Mutex
	var grants larkgate.Always
	const session = "99999999-9999-4999-8999-999999999999"
	out, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	defer writer.Close()
	cmd := exec.Command("/bin/sh", "-c", `trap 'exit 0' TERM; /bin/sh -c 'trap "" TERM; echo ready; while :; do sleep 30; done' & wait`)
	cmd.SysProcAttr = osproc.GroupAttr()
	cmd.Stdout = writer
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = writer.Close()
	p := NewProcess(agentexec.ProcessStart{ID: session, Agent: "claude", Cmd: cmd, Stdin: stdin}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	p.WatchedOn(nil, nil, false)
	p.Started()
	owner.Register(session, "", p)
	go func() { _ = cmd.Wait(); p.Ended(); p.ExitHandled() }()
	t.Cleanup(func() { _ = osproc.StopGroup(cmd.Process.Pid, true) })
	_ = out.SetReadDeadline(time.Now().Add(10 * time.Second))
	reader := bufio.NewReader(out)
	if line, err := reader.ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("child startup: %q %v", line, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if restart, exited, err := owner.ResetPermissions(ctx, session, true, &connection, &grants, func(string) bool { return false }); err != nil || restart || !exited {
		t.Fatalf("reset: restart %v, err %v", restart, err)
	}
	if _, err := reader.ReadByte(); err != io.EOF {
		t.Fatalf("cached-rule child survived reset: %v", err)
	}
}
