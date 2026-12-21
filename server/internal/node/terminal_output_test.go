package node

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const outputTestSession = "test-session"

func localOutputSecret(fill byte) string {
	return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 32))
}

type outputTestSocket struct {
	net.Conn
	dec *json.Decoder
}

func localOutputSocket(t *testing.T, ctx context.Context, n *Node, nonce string) *outputTestSocket {
	t.Helper()
	local, node := net.Pipe()
	t.Cleanup(func() { _ = local.Close() })
	go func() {
		defer node.Close()
		n.serveTerminalOutput(ctx, node, json.RawMessage(`{"nonce":"`+nonce+`"}`))
	}()
	return &outputTestSocket{Conn: local, dec: json.NewDecoder(local)}
}

func (s *outputTestSocket) reply(t *testing.T) terminalOutputOpenReply {
	t.Helper()
	var got terminalOutputOpenReply
	if err := s.dec.Decode(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

func (s *outputTestSocket) pending(t *testing.T) {
	t.Helper()
	if got := s.reply(t); got != (terminalOutputOpenReply{Pending: true}) {
		t.Fatalf("pending reply = %+v", got)
	}
}

func (s *outputTestSocket) admitted(t *testing.T, u devicewire.TerminalOutputLeaseUpdate) {
	t.Helper()
	if got := s.reply(t); got != (terminalOutputOpenReply{Proof: u.Proof, MachineID: u.MachineID.String(), LeaseMS: 15000}) {
		t.Fatalf("admission reply = %+v", got)
	}
}

func (s *outputTestSocket) closed(t *testing.T) {
	t.Helper()
	var got json.RawMessage
	if err := s.dec.Decode(&got); !errors.Is(err, io.EOF) {
		t.Fatalf("socket = %s, %v; want EOF", got, err)
	}
}

func outputLease(n *Node, nonce string) devicewire.TerminalOutputLeaseUpdate {
	return devicewire.TerminalOutputLeaseUpdate{MachineID: wireids.MachineID(n.machineID), SessionID: outputTestSession,
		WatchID: devicewire.TerminalOutputWatchID(localOutputSecret(1)), Nonce: nonce, Proof: localOutputSecret(2)}
}

func installLocalOutputWatch(ctx context.Context, n *Node, id devicewire.TerminalOutputWatchID) *termStream {
	s := newTestStream(func() {}, n.terminalOutputWatch(ctx, id))
	n.setTermStream(outputTestSession, s)
	return s
}

func TestTerminalOutputNegotiationAndLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		n := &Node{machineID: "canonical", peer: rpc.New("n", io.Discard)}
		nonce := localOutputSecret(3)
		for _, watchID := range []devicewire.TerminalOutputWatchID{"", "invalid"} {
			installLocalOutputWatch(ctx, n, watchID)
			s := localOutputSocket(t, ctx, n, nonce)
			if got := s.reply(t); got.Error == "" || got.Pending || got.Proof != "" {
				t.Fatalf("legacy or disabled watch yielded %+v", got)
			}
		}
		if got := (&standby{}).answer(sockRequest{Kind: terminalOutputOpen}); got.(map[string]any)["away"] != true {
			t.Fatalf("standby response = %+v", got)
		}
		u := outputLease(n, nonce)
		installLocalOutputWatch(ctx, n, u.WatchID)
		if n.applyTerminalOutput(ctx, u, true) {
			t.Fatal("grant without a pending socket succeeded")
		}
		s := localOutputSocket(t, ctx, n, nonce)
		s.pending(t)
		wrong := u
		wrong.MachineID = "alias"
		if n.applyTerminalOutput(ctx, wrong, true) {
			t.Fatal("Node accepted a non-canonical machine")
		}
		wrong = u
		wrong.WatchID = devicewire.TerminalOutputWatchID(localOutputSecret(20))
		if n.applyTerminalOutput(ctx, wrong, true) {
			t.Fatal("Node accepted an obsolete watch")
		}
		otherConn, closeOther := context.WithCancel(ctx)
		defer closeOther()
		if n.applyTerminalOutput(otherConn, u, true) {
			t.Fatal("Node accepted proof from a different connection")
		}
		if !n.applyTerminalOutput(ctx, u, true) || n.applyTerminalOutput(ctx, u, true) {
			t.Fatal("a grant did not admit exactly once")
		}
		s.admitted(t, u)
		time.Sleep(devicewire.TerminalOutputRenewal) // sleep-ok: virtual synctest time reaches the renewal interval
		wrong = u
		wrong.Proof = localOutputSecret(20)
		if n.applyTerminalOutput(ctx, wrong, false) || !n.applyTerminalOutput(ctx, u, false) {
			t.Fatal("only a matching proof may renew")
		}
		time.Sleep(devicewire.TerminalOutputLease - time.Nanosecond) // sleep-ok: virtual synctest time stops just before expiry
		synctest.Wait()
		active := n.termOutput.Viewer(nonce) != nil
		if !active {
			t.Fatal("renewed lease expired early")
		}
		time.Sleep(time.Nanosecond) // sleep-ok: virtual synctest time reaches lease expiry
		s.closed(t)
		if n.applyTerminalOutput(ctx, u, false) {
			t.Fatal("expired lease revived")
		}
		reopened := localOutputSocket(t, ctx, n, nonce)
		if got := reopened.reply(t); got.Error == "" || got.Pending {
			t.Fatalf("consumed nonce reopened: %+v", got)
		}
	})
}

func TestTerminalOutputRevocation(t *testing.T) {
	for _, mode := range []string{"pending", "granted", "watch replacement", "unwatch", "disconnect", "reload"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				n := &Node{machineID: "canonical", peer: rpc.New("n", io.Discard), reload: &ResidentReload{}}
				n.reload.peer(n.peer, func() {}, n.termOutput.RevokeAll)
				nonce := localOutputSecret(3)
				u := outputLease(n, nonce)
				installLocalOutputWatch(ctx, n, u.WatchID)
				s := localOutputSocket(t, ctx, n, nonce)
				s.pending(t)
				if mode != "pending" {
					if !n.applyTerminalOutput(ctx, u, true) {
						t.Fatal("grant refused")
					}
					s.admitted(t, u)
				}
				switch mode {
				case "pending", "granted":
					u.Revoke = true
					wrong := u
					wrong.WatchID = devicewire.TerminalOutputWatchID(localOutputSecret(20))
					if n.applyTerminalOutput(ctx, wrong, false) {
						t.Fatal("obsolete watch revoked a socket")
					}
					if !n.applyTerminalOutput(ctx, u, false) {
						t.Fatal("revoke did not find the socket")
					}
					u.Revoke = false
				case "watch replacement":
					installLocalOutputWatch(ctx, n, devicewire.TerminalOutputWatchID(localOutputSecret(20)))
				case "unwatch":
					n.terminalUnwatch(u.SessionID.String())
				case "disconnect":
					cancel()
				case "reload":
					if err := n.reload.Prepare(ctx); err != nil {
						t.Fatal(err)
					}
				}
				s.closed(t)
				if n.applyTerminalOutput(ctx, u, true) {
					t.Fatal("late grant after revocation succeeded")
				}
				if n.applyTerminalOutput(ctx, u, false) {
					t.Fatal("late renewal after revocation succeeded")
				}
			})
		})
	}
}

type localOutputTestHost struct {
	host.Host
	callbacks chan func(host.Frame)
}

func (*localOutputTestHost) Kind() string     { return host.Herdr }
func (*localOutputTestHost) CanObserve() bool { return true }
func (*localOutputTestHost) CanControl() bool { return true }
func (*localOutputTestHost) PaneSize(context.Context, host.PaneRef) (int, int, error) {
	return 40, 2, nil
}
func (h *localOutputTestHost) Observe(ctx context.Context, _ host.PaneRef, _, _ int, fn func(host.Frame)) error {
	h.callbacks <- fn
	<-ctx.Done()
	return ctx.Err()
}
func (h *localOutputTestHost) Control(_ context.Context, _ host.PaneRef, _, _ int, _ bool, fn func(host.Frame)) (host.Control, error) {
	h.callbacks <- fn
	return &fakeTermControl{done: make(chan struct{})}, nil
}

func TestTerminalOutputFrameParity(t *testing.T) {
	for _, ctl := range []*termControl{nil, {Cols: 40, Rows: 2}} {
		name := "observe"
		if ctl != nil {
			name = "control"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				engine := &localOutputTestHost{callbacks: make(chan func(host.Frame), 1)}
				n := &Node{machineID: "canonical", agents: map[string]host.Agent{outputTestSession: {PaneID: "w:p"}},
					hosts: host.NewRegistry(engine), secrets: newSecretStage()}
				const sensitive = "fictional-test-value"
				n.handoffs().scrub.Add([]byte(sensitive))
				managerWire, nodeWire := net.Pipe()
				defer managerWire.Close()
				defer nodeWire.Close()
				n.peer = rpc.New("n", nodeWire)
				n.peer.LineFilter = n.scrubRPCLine
				n.peer.OnRequest = n.handle
				manager := rpc.New("m", managerWire)
				seen := make(chan devicewire.TerminalFrame, 3)
				manager.OnEvent = func(event string, raw json.RawMessage) {
					if event == terminalFrameEvent {
						var frame devicewire.TerminalFrame
						if json.Unmarshal(raw, &frame) == nil {
							seen <- frame
						}
					}
				}
				go func() { _ = n.peer.Serve(ctx, nodeWire) }()
				go func() { _ = manager.Serve(ctx, managerWire) }()
				u := outputLease(n, localOutputSecret(3))
				var watch struct {
					LocalOutput bool `json:"local_output"`
				}
				if err := manager.Call(ctx, "terminal.watch", map[string]any{
					"session_id": u.SessionID, "output_watch_id": u.WatchID, "control": ctl,
				}, &watch); err != nil || !watch.LocalOutput {
					t.Fatalf("watch response = %+v, %v", watch, err)
				}
				push := <-engine.callbacks
				s := localOutputSocket(t, ctx, n, u.Nonce)
				s.pending(t)
				var granted devicewire.TerminalOutputGranted
				grant := devicewire.TerminalOutputGrant{MachineID: u.MachineID, SessionID: u.SessionID,
					WatchID: u.WatchID, Nonce: u.Nonce, Proof: u.Proof}
				if err := manager.Call(ctx, devicewire.MethodTerminalOutputGrant, grant, &granted); err != nil || !granted.Admitted {
					t.Fatalf("grant response = %+v, %v", granted, err)
				}
				s.admitted(t, u)
				push(gateFrame(sensitive, true))
				push(gateFrame("delta-a", false))
				push(gateFrame("delta-b", false))
				for seq, content := range []string{proto.Redacted, "delta-adelta-b"} {
					fromHub := <-seen
					var local devicewire.TerminalFrame
					if err := s.dec.Decode(&local); err != nil {
						t.Fatal(err)
					}
					data, err := base64.StdEncoding.DecodeString(local.Data)
					if local != fromHub || local.Seq != seq+1 || local.Full != (seq == 0) ||
						local.Epoch == "" || local.Cols != 40 || local.Rows != 2 || err != nil ||
						string(data) != content {
						t.Fatalf("frame %d local=%+v hub=%+v decoded=%q (%v)", seq+1, local, fromHub, data, err)
					}
				}
				if err := manager.Call(ctx, "terminal.unwatch", map[string]any{"session_id": u.SessionID}, nil); err != nil {
					t.Fatal(err)
				}
				s.closed(t)
			})
		})
	}
}

func TestTerminalOutputSlowReaderDoesNotDelayHub(t *testing.T) {
	for _, tc := range []struct {
		name  string
		data  string
		count int
	}{
		{name: "64 frames", data: "YQ==", count: 65},
		{name: "1 MiB", data: strings.Repeat("YQAA", 53<<10), count: 5},
		{name: "256 KiB frame", data: strings.Repeat("YQAA", 64<<10), count: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				var hub bytes.Buffer
				n := &Node{machineID: "canonical", peer: rpc.New("n", &hub), secrets: newSecretStage()}
				stream := installLocalOutputWatch(ctx, n, devicewire.TerminalOutputWatchID(localOutputSecret(1)))
				slow := outputLease(n, localOutputSecret(3))
				fast := outputLease(n, localOutputSecret(4))
				slowSock := localOutputSocket(t, ctx, n, slow.Nonce)
				fastSock := localOutputSocket(t, ctx, n, fast.Nonce)
				slowSock.pending(t)
				fastSock.pending(t)
				if !n.applyTerminalOutput(ctx, slow, true) || !n.applyTerminalOutput(ctx, fast, true) {
					t.Fatal("could not admit both viewers")
				}
				slowSock.admitted(t, slow)
				fastSock.admitted(t, fast)
				start := time.Now()
				emitter := newTerminalEmitter(n, outputTestSession, stream)
				for i := range tc.count {
					emitter.Emit(host.Frame{Full: true, Width: 40, Height: 2, Data: tc.data})
					if tc.count > 1 {
						var frame devicewire.TerminalFrame
						if err := fastSock.dec.Decode(&frame); err != nil || frame.Seq != i+1 {
							t.Fatalf("fast viewer got seq %d, err %v", frame.Seq, err)
						}
						synctest.Wait()
					}
				}
				slowSock.closed(t)
				if tc.count == 1 {
					fastSock.closed(t)
				}
				if got := bytes.Count(hub.Bytes(), []byte("\n")); got != tc.count || !time.Now().Equal(start) {
					t.Fatalf("Hub got %d/%d frames over %s", got, tc.count, time.Since(start))
				}
			})
		})
	}
}
