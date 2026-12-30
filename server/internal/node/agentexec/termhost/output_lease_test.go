package termhost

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
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/secretref/scrub"
)

const (
	outputTestSession = "test-session"
	outputTestMachine = "canonical"
)

func localOutputSecret(fill byte) string {
	return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 32))
}

// outputRig is a connection whose hub reads into a writer, for the local sockets that read along.
type outputRig struct {
	*testTerminals
	m *Manager
}

func newOutputRig(hub io.Writer) *outputRig {
	d := newTestTerminals("")
	return &outputRig{d, NewManager(&d.streams, NewLink(rpc.New("n", hub), nil, scrub.NewSecretScrubber(), "", Lease), d)}
}

func (n *outputRig) watch(ctx context.Context, id devicewire.TerminalOutputWatchID) *Stream {
	s := NewStream(func() {}, n.m.WatchFor(ctx, outputTestMachine, id))
	n.streams.Set(outputTestSession, s)
	return s
}

func (n *outputRig) apply(ctx context.Context, u devicewire.TerminalOutputLeaseUpdate, grant bool) bool {
	return n.m.applyOutput(ctx, outputTestMachine, u, grant)
}

func (n *outputRig) socket(t *testing.T, ctx context.Context, nonce string) *outputTestSocket {
	t.Helper()
	local, node := net.Pipe()
	t.Cleanup(func() { _ = local.Close() })
	go func() {
		defer node.Close()
		n.m.ServeOutput(node, n.m.ReserveOutput(ctx, outputTestMachine, nonce))
	}()
	return &outputTestSocket{Conn: local, dec: json.NewDecoder(local)}
}

func outputLease(nonce string) devicewire.TerminalOutputLeaseUpdate {
	return devicewire.TerminalOutputLeaseUpdate{MachineID: outputTestMachine, SessionID: outputTestSession,
		WatchID: devicewire.TerminalOutputWatchID(localOutputSecret(1)), Nonce: nonce, Proof: localOutputSecret(2)}
}

type outputTestSocket struct {
	net.Conn
	dec *json.Decoder
}

func (s *outputTestSocket) reply(t *testing.T) outputOpenReply {
	t.Helper()
	var got outputOpenReply
	if err := s.dec.Decode(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

func (s *outputTestSocket) pending(t *testing.T) {
	t.Helper()
	if got := s.reply(t); got != (outputOpenReply{Pending: true}) {
		t.Fatalf("pending reply = %+v", got)
	}
}

func (s *outputTestSocket) admitted(t *testing.T, u devicewire.TerminalOutputLeaseUpdate) {
	t.Helper()
	if got := s.reply(t); got != (outputOpenReply{Proof: u.Proof, MachineID: u.MachineID.String(), LeaseMS: 15000}) {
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

func TestTerminalOutputNegotiationAndLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		n := newOutputRig(io.Discard)
		nonce := localOutputSecret(3)
		for _, watchID := range []devicewire.TerminalOutputWatchID{"", "invalid"} {
			n.watch(ctx, watchID)
			s := n.socket(t, ctx, nonce)
			if got := s.reply(t); got.Error == "" || got.Pending || got.Proof != "" {
				t.Fatalf("legacy or disabled watch yielded %+v", got)
			}
		}
		u := outputLease(nonce)
		n.watch(ctx, u.WatchID)
		if n.apply(ctx, u, true) {
			t.Fatal("grant without a pending socket succeeded")
		}
		s := n.socket(t, ctx, nonce)
		s.pending(t)
		wrong := u
		wrong.MachineID = "alias"
		if n.apply(ctx, wrong, true) {
			t.Fatal("Node accepted a non-canonical machine")
		}
		wrong = u
		wrong.WatchID = devicewire.TerminalOutputWatchID(localOutputSecret(20))
		if n.apply(ctx, wrong, true) {
			t.Fatal("Node accepted an obsolete watch")
		}
		otherConn, closeOther := context.WithCancel(ctx)
		defer closeOther()
		if n.apply(otherConn, u, true) {
			t.Fatal("Node accepted proof from a different connection")
		}
		if !n.apply(ctx, u, true) || n.apply(ctx, u, true) {
			t.Fatal("a grant did not admit exactly once")
		}
		s.admitted(t, u)
		time.Sleep(devicewire.TerminalOutputRenewal) // sleep-ok: virtual synctest time reaches the renewal interval
		wrong = u
		wrong.Proof = localOutputSecret(20)
		if n.apply(ctx, wrong, false) || !n.apply(ctx, u, false) {
			t.Fatal("only a matching proof may renew")
		}
		time.Sleep(devicewire.TerminalOutputLease - time.Nanosecond) // sleep-ok: virtual synctest time stops just before expiry
		synctest.Wait()
		active := n.streams.out.Viewer(nonce) != nil
		if !active {
			t.Fatal("renewed lease expired early")
		}
		time.Sleep(time.Nanosecond) // sleep-ok: virtual synctest time reaches lease expiry
		s.closed(t)
		if n.apply(ctx, u, false) {
			t.Fatal("expired lease revived")
		}
		reopened := n.socket(t, ctx, nonce)
		if got := reopened.reply(t); got.Error == "" || got.Pending {
			t.Fatalf("consumed nonce reopened: %+v", got)
		}
	})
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
				n := newOutputRig(&hub)
				stream := n.watch(ctx, devicewire.TerminalOutputWatchID(localOutputSecret(1)))
				slow := outputLease(localOutputSecret(3))
				fast := outputLease(localOutputSecret(4))
				slowSock := n.socket(t, ctx, slow.Nonce)
				fastSock := n.socket(t, ctx, fast.Nonce)
				slowSock.pending(t)
				fastSock.pending(t)
				if !n.apply(ctx, slow, true) || !n.apply(ctx, fast, true) {
					t.Fatal("could not admit both viewers")
				}
				slowSock.admitted(t, slow)
				fastSock.admitted(t, fast)
				start := time.Now()
				emitter := newEmitter(n.m, outputTestSession, stream)
				for i := range tc.count {
					emitter.emit(host.Frame{Full: true, Width: 40, Height: 2, Data: tc.data})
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
