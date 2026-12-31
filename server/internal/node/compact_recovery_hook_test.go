package node

import (
	"encoding/json"
	"io"
	"net"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

func compactRecoveryHookLine(t *testing.T, sid string) []byte {
	t.Helper()
	in := startHook(sid)
	in.Source = "compact"
	input, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	line, err := json.Marshal(sockRequest{Kind: "hook", Input: input})
	if err != nil {
		t.Fatal(err)
	}
	return append(line, '\n')
}

// nativeRecoveryNode wires the standard compact SessionStart answer, process and seeded row shared by the
// direct hook and socket-delivery tests.
func nativeRecoveryNode(t *testing.T, sid string) *Node {
	t.Helper()
	n, _ := closeoutHookNode(t, func(method string, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID    string `json:"session_id"`
			RecoveryID   string `json:"recovery_id"`
			RecoveryOnly bool   `json:"recovery_only"`
		}
		if method != "assistant.context" || json.Unmarshal(raw, &p) != nil || p.SessionID != sid ||
			p.RecoveryID == "" || !p.RecoveryOnly {
			t.Errorf("request: %s %s", method, raw)
		}
		return contextAnswer{RecoveryID: p.RecoveryID, Recovery: "native recovery block"}, nil
	})
	n.processes.Register(sid, "", testProc(agentexec.ProcessStart{ID: agentexec.SessionID(sid), Agent: "claude"}))
	recordtest.Put(n.state, sid, recordtest.Row{Launcher: "claude", Cwd: "/example"})
	return n
}

// The recovery number is consumed only after the reply bytes are written to the socket.
func TestCompactRecoveryHookReceiptAfterSocketWrite(t *testing.T) {
	const sid = "33333333-4444-5555-6666-777777777777"
	for _, failWrite := range []bool{false, true} {
		name := "successful write consumes"
		if failWrite {
			name = "failed write keeps"
		}
		t.Run(name, func(t *testing.T) {
			n := nativeRecoveryNode(t, sid)
			server, client := net.Pipe()
			done := make(chan struct{})
			go func() { defer close(done); n.serveSock(t.Context(), server) }()
			if _, err := client.Write(compactRecoveryHookLine(t, sid)); err != nil {
				t.Fatal(err)
			}
			if failWrite {
				_ = client.Close()
				<-done
				st, _ := recordtest.Get(n.state, sid)
				if st.RecoveryPending == "" {
					t.Fatal("recovery consumed when the socket write failed")
				}
				return
			}
			// One byte unblocks the writer only partially; the receipt must wait for the rest.
			one := make([]byte, 1)
			if _, err := client.Read(one); err != nil {
				t.Fatal(err)
			}
			if st, _ := recordtest.Get(n.state, sid); st.RecoveryPending == "" {
				t.Fatal("recovery consumed before the full reply was written")
			}
			_, _ = io.ReadAll(client)
			<-done
			if st, _ := recordtest.Get(n.state, sid); st.RecoveryPending != "" {
				t.Fatal("recovery survived a written reply")
			}
		})
	}
}
