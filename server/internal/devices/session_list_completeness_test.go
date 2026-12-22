package devices

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestCurrentConnectionListCompleteRequiresInitialListAndCompleteSnapshot(t *testing.T) {
	oldWait := initialListRetryWait
	initialListRetryWait = 30 * time.Millisecond
	t.Cleanup(func() { initialListRetryWait = oldWait })

	d := newTestDevices(t)
	var listCalls atomic.Int32
	var nodePeer atomic.Pointer[rpc.Peer]
	allowInitialList := make(chan struct{})
	firstListSeen := make(chan struct{}, 1)

	dial := func(context.Context) (net.Conn, error) {
		managerSide, nodeSide := net.Pipe()
		p := rpc.New("n", nodeSide)
		nodePeer.Store(p)
		p.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			switch method {
			case "node.info":
				return proto.NodeInfo{Hostname: "box", OS: "linux", Arch: "amd64", Home: "/home/me", Version: "test"}, nil
			case "sessions.list":
				call := listCalls.Add(1)
				if call == 1 {
					select {
					case firstListSeen <- struct{}{}:
					default:
					}
					<-allowInitialList
					return nil, errors.New("transient list failure")
				}
				if call == 2 {
					return map[string]any{"sessions": []proto.Session{{SessionID: "partial"}}, "incomplete": true}, nil
				}
				return map[string]any{"sessions": []proto.Session{{SessionID: "full"}}}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		}
		go func() { _ = p.Serve(context.Background(), nodeSide); nodeSide.Close() }()
		return managerSide, nil
	}

	m := newMachine(d, MachineConfig{ID: "box", Name: "box", Kind: "ssh"})
	m.dialNode = dial
	d.addEntry(m)
	runMachine(t, m)

	select {
	case <-firstListSeen:
	case <-time.After(3 * time.Second):
		t.Fatal("initial sessions.list did not start")
	}

	// An early sessions.changed before initial sessions.list succeeds must not mark the connection's list complete.
	if err := nodePeer.Load().Notify("sessions.changed", map[string]any{"sessions": []proto.Session{{SessionID: "early"}}}); err != nil {
		t.Fatalf("notify early sessions.changed: %v", err)
	}
	eventually(t, 3*time.Second, "early sessions.changed applied", func() bool {
		list, ok := d.Sessions("box")
		return ok && len(list) == 1 && list[0].SessionID == "early"
	})
	if d.CurrentConnectionListComplete("box") {
		t.Fatal("early sessions.changed before initial sessions.list marked list complete")
	}

	// Unblock the failing first sessions.list; retryInitialSessionGate must still retry even though early sessions.changed arrived.
	// Call 2 returns incomplete: true, so CurrentConnectionListComplete must remain false.
	close(allowInitialList)
	eventually(t, 3*time.Second, "retried sessions.list completed with incomplete=true", func() bool {
		list, ok := d.Sessions("box")
		return listCalls.Load() >= 2 && ok && len(list) == 1 && list[0].SessionID == "partial"
	})
	if d.CurrentConnectionListComplete("box") {
		t.Fatal("incomplete sessions.list marked list complete")
	}

	// An incomplete sessions.changed keeps completeness false; a subsequent complete sessions.changed enables it.
	if err := nodePeer.Load().Notify("sessions.changed", map[string]any{"sessions": []proto.Session{{SessionID: "still-partial"}}, "incomplete": true}); err != nil {
		t.Fatalf("notify incomplete sessions.changed: %v", err)
	}
	eventually(t, 3*time.Second, "incomplete sessions.changed applied", func() bool {
		list, ok := d.Sessions("box")
		return ok && len(list) == 1 && list[0].SessionID == "still-partial"
	})
	if d.CurrentConnectionListComplete("box") {
		t.Fatal("incomplete sessions.changed marked list complete")
	}

	if err := nodePeer.Load().Notify("sessions.changed", map[string]any{"sessions": []proto.Session{{SessionID: "complete"}}}); err != nil {
		t.Fatalf("notify complete sessions.changed: %v", err)
	}
	eventually(t, 3*time.Second, "complete sessions.changed enables CurrentConnectionListComplete", func() bool {
		list, ok, complete := d.SessionsSnapshot("box")
		return ok && complete && len(list) == 1 && list[0].SessionID == "complete"
	})
}

func TestEarlyEventCompletenessSurvivesInitialListRevisionFence(t *testing.T) {
	for _, tc := range []struct {
		name            string
		earlyIncomplete bool
		wantComplete    bool
	}{
		{name: "complete_early_event", earlyIncomplete: false, wantComplete: true},
		{name: "incomplete_early_event", earlyIncomplete: true, wantComplete: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newTestDevices(t)
			forwarded := recordSessionEventStatuses(d)
			var nodePeer atomic.Pointer[rpc.Peer]
			allowInitialList := make(chan struct{})
			firstListSeen := make(chan struct{}, 1)
			initialReplySent := make(chan struct{}, 1)

			dial := func(context.Context) (net.Conn, error) {
				managerSide, nodeSide := net.Pipe()
				p := rpc.New("n", nodeSide)
				nodePeer.Store(p)
				p.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
					switch method {
					case "node.info":
						return proto.NodeInfo{Hostname: "box", OS: "linux", Arch: "amd64", Home: "/home/me", Version: "test"}, nil
					case "sessions.list":
						select {
						case firstListSeen <- struct{}{}:
						default:
						}
						<-allowInitialList
						defer func() {
							select {
							case initialReplySent <- struct{}{}:
							default:
							}
						}()
						return map[string]any{"sessions": []proto.Session{{SessionID: "stale-initial"}}}, nil
					default:
						return map[string]any{"ok": true}, nil
					}
				}
				go func() { _ = p.Serve(context.Background(), nodeSide); nodeSide.Close() }()
				return managerSide, nil
			}

			m := newMachine(d, MachineConfig{ID: "box", Name: "box", Kind: "ssh"})
			m.dialNode = dial
			d.addEntry(m)
			runMachine(t, m)

			select {
			case <-firstListSeen:
			case <-time.After(3 * time.Second):
				t.Fatal("initial sessions.list did not start")
			}

			payload := map[string]any{"sessions": []proto.Session{{SessionID: "early-event", Status: proto.StatusDone}}}
			if tc.earlyIncomplete {
				payload["incomplete"] = true
			}
			if err := nodePeer.Load().Notify("sessions.changed", payload); err != nil {
				t.Fatalf("notify early sessions.changed: %v", err)
			}
			eventually(t, 3*time.Second, "early sessions.changed applied", func() bool {
				list, ok, complete := d.SessionsSnapshot("box")
				return ok && !complete && len(list) == 1 && list[0].SessionID == "early-event"
			})

			close(allowInitialList)
			select {
			case <-initialReplySent:
			case <-time.After(3 * time.Second):
				t.Fatal("initial sessions.list did not reply")
			}

			eventually(t, 3*time.Second, "initialListDone marked after revision-fenced sessions.list", func() bool {
				m.mu.Lock()
				done := m.initialListDone
				m.mu.Unlock()
				return done
			})

			list, ok, complete := d.SessionsSnapshot("box")
			if !ok || len(list) != 1 || list[0].SessionID != "early-event" {
				t.Fatalf("snapshot after revision-fenced initial list = (%+v, ok=%v), want [early-event]", list, ok)
			}
			if complete != tc.wantComplete {
				t.Fatalf("snapshot complete=%v after revision-fenced initial list, want %v", complete, tc.wantComplete)
			}
			if tc.wantComplete {
				eventually(t, 3*time.Second, "publish the accepted early event once it becomes complete", func() bool {
					got := forwarded()
					return len(got) == 2 && got[0] == proto.StatusDone && got[1] == proto.StatusDone
				})
			} else if got := forwarded(); len(got) != 1 {
				t.Fatalf("incomplete report repeated: %v", got)
			}
			if d.CurrentConnectionListComplete("box") != tc.wantComplete {
				t.Fatalf("CurrentConnectionListComplete=%v, want %v", d.CurrentConnectionListComplete("box"), tc.wantComplete)
			}
		})
	}
}

func TestSessionsSnapshotConcurrentReadWrite(t *testing.T) {
	d := newTestDevices(t)
	a, b := net.Pipe()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	peer := rpc.New("m", a)
	m := newMachine(d, MachineConfig{ID: "box", Name: "box", Kind: "ssh"})
	m.mu.Lock()
	m.peer, m.online = peer, true
	m.mu.Unlock()
	d.addEntry(m)

	full := []proto.Session{{SessionID: "full-1"}, {SessionID: "full-2"}}
	partial := []proto.Session{{SessionID: "partial"}}
	m.setSessionsState(full, true, true)

	const iters = 400
	var wg sync.WaitGroup
	var errCh = make(chan string, 4)
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range iters {
			if i%2 == 0 {
				m.setSessionsState(partial, true, false)
			} else {
				m.setSessionsState(full, true, true)
			}
		}
	}()
	go func() {
		defer wg.Done()
		var buf []proto.Session
		for i := range iters {
			var list []proto.Session
			var ok, complete bool
			if i%2 == 0 {
				list, ok, complete = d.SessionsSnapshot("box")
			} else {
				list, ok, complete = d.AppendSessionsSnapshot(buf[:0], "box")
				buf = list
			}
			if !ok {
				errCh <- "machine disappeared during concurrent snapshot"
				return
			}
			if complete && (len(list) != 2 || list[0].SessionID != "full-1" || list[1].SessionID != "full-2") {
				errCh <- "complete=true observed with partial session list"
				return
			}
			if !complete && (len(list) != 1 || list[0].SessionID != "partial") {
				errCh <- "complete=false observed with full session list"
				return
			}
		}
	}()
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Fatal(msg)
	}
}
