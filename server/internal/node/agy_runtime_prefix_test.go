//go:build !node_shard || node_agy

package node

import (
	"context"
	"encoding/json"
	"net"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAgyDesktopAndRemoteRuntimeForConfirmedMissing(t *testing.T) {
	cases := []struct {
		name  string
		hello map[string]any
		sid   string
	}{
		{
			name: "antigravity-desktop",
			hello: map[string]any{
				"runtime": agyDesktopRuntimeID,
				"name":    "Antigravity Desktop",
				"agent":   agyDesktopRuntimeID,
				"version": "test",
				"caps":    map[string]any{"start": true, "send": true},
			},
			sid: "desktop-agy-11111111-2222-4333-8444-555555555555",
		},
		{
			name:  "agy-remote",
			hello: agyRemoteHello(),
			sid:   "agyr-11111111-2222-4333-8444-555555555555",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n, _ := runtimeNode(t)
			rt := dialRuntime(t, n, tc.hello)
			rt.answer = func(method string, _ json.RawMessage) (any, error) {
				if method == "session.items" {
					return nil, &rpc.Error{Code: codeNotFound, Message: "session missing"}
				}
				return map[string]any{"ok": true}, nil
			}

			if tc.name == agyDesktopRuntimeID {
				if _, err := n.handle(context.Background(), "session.info", json.RawMessage(`{"session_id":"`+tc.sid+`"}`)); rpcCode(err) != "runtime_away" {
					t.Fatalf("pre-list desktop session.info(%s) = %q (%v), want runtime_away", tc.sid, rpcCode(err), err)
				}
				if err := rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{}}); err != nil {
					t.Fatal(err)
				}
				waitFor(t, "desktop initial list", func() bool { return n.runtimes.hasListedRuntimePrefix(tc.sid) })
			}
			_, err := n.handle(context.Background(), "session.info", json.RawMessage(`{"session_id":"`+tc.sid+`"}`))
			if rpcCode(err) != codeNotFound || !confirmedMissingFlag(err) {
				t.Fatalf("session.info(%s) = code %q confirmed=%v (%v), want not_found with confirmed_missing=true",
					tc.sid, rpcCode(err), confirmedMissingFlag(err), err)
			}
			if gone := n.runtimes.goneOf(tc.sid); rpcCode(gone) != codeNotFound {
				t.Fatalf("goneOf(%s) = %v, want cached not_found", tc.sid, gone)
			}
		})
	}
}

func TestAgyDesktopAndRemotePendingRuntimeStopFailsClosed(t *testing.T) {
	cases := []struct {
		name  string
		hello runtimeHello
		sid   string
	}{
		{
			name:  "antigravity-desktop",
			hello: runtimeHello{Runtime: agyDesktopRuntimeID, Agent: agyDesktopRuntimeID, Name: "Antigravity Desktop"},
			sid:   "desktop-agy-11111111-2222-4333-8444-555555555555",
		},
		{
			name:  "agy-remote",
			hello: runtimeHello{Runtime: "agy-remote", Agent: agyAgent, Name: "Antigravity Remote"},
			sid:   "agyr-11111111-2222-4333-8444-555555555555",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n, _, _ := herdrNode(t)
			compSide, nodeSide := net.Pipe()
			t.Cleanup(func() { _ = compSide.Close(); _ = nodeSide.Close() })
			n.runtimes = newRuntimeRegistry()
			conn := n.runtimes.add(rpc.New("node", nodeSide))
			conn.ready = true
			conn.sessionsListed = false
			conn.hello = tc.hello

			_, err := request(t, n, "session.stop", map[string]any{"session_id": tc.sid})
			if code, _ := refusalOf(t, err); code != "runtime_away" {
				t.Fatalf("pending %s session.stop(%s) got code=%q err=%v, want runtime_away", tc.name, tc.sid, code, err)
			}
		})
	}
}

func TestAgyDesktopAndRemoteListedAndAssistantPrefixLookup(t *testing.T) {
	reg := newRuntimeRegistry()
	addConn := func(hello runtimeHello, listed bool) *runtimeConn {
		compSide, nodeSide := net.Pipe()
		t.Cleanup(func() { _ = compSide.Close(); _ = nodeSide.Close() })
		c := reg.add(rpc.New("node", nodeSide))
		c.ready = true
		c.sessionsListed = listed
		c.hello = hello
		return c
	}

	desktop := addConn(runtimeHello{Runtime: agyDesktopRuntimeID, Agent: agyDesktopRuntimeID, Name: "Antigravity Desktop"}, true)
	remoteHello := runtimeHello{Runtime: "agy-remote", Agent: agyAgent, Name: "Antigravity Remote"}
	remoteHello.Caps.Assistant = true
	remoteHello.Caps.RemoteAgent = true
	remote := addConn(remoteHello, true)

	desktopSID := "desktop-agy-11111111-2222-4333-8444-555555555555"
	remoteSID := "agyr-11111111-2222-4333-8444-555555555555"
	cliSID := "agy-11111111-2222-4333-8444-555555555555"

	if got := reg.listedByPrefix(desktopSID); len(got) != 1 || got[0] != desktop {
		t.Fatalf("listedByPrefix(%s) = %v, want [%v]", desktopSID, got, desktop)
	}
	if got := reg.listedByPrefix(remoteSID); len(got) != 1 || got[0] != remote {
		t.Fatalf("listedByPrefix(%s) = %v, want [%v]", remoteSID, got, remote)
	}
	if got := reg.listedByPrefix(cliSID); len(got) != 0 {
		t.Fatalf("listedByPrefix(%s) unexpectedly matched %v", cliSID, got)
	}
	if got, ok := reg.assistantRuntimeByPrefix(remoteSID); !ok || got != remote {
		t.Fatalf("assistantRuntimeByPrefix(%s) = (%v, %v), want (%v, true)", remoteSID, got, ok, remote)
	}
	if got, ok := reg.assistantRuntimeByPrefix(cliSID); ok || got != nil {
		t.Fatalf("assistantRuntimeByPrefix(%s) unexpectedly matched (%v, %v)", cliSID, got, ok)
	}
	if got, ok := reg.assistantRuntimeByPrefix(desktopSID); ok || got != nil {
		t.Fatalf("assistantRuntimeByPrefix(%s) unexpectedly matched (%v, %v)", desktopSID, got, ok)
	}
}
