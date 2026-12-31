//go:build !node_shard || node_runtime

package node

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestRuntimeSessionModesLauncher(t *testing.T) {
	for _, session := range []struct {
		name      string
		assistant bool
		pane      string
		modes     bool
	}{
		{name: "agent with modes", modes: true},
		{name: "agent without modes"},
		{name: "assistant with modes", assistant: true, modes: true},
		{name: "assistant without modes", assistant: true},
		{name: "assistant with runtime pane and modes", assistant: true, pane: "w1:p1", modes: true},
		{name: "assistant with runtime pane without modes", assistant: true, pane: "w1:p1"},
	} {
		t.Run(session.name, func(t *testing.T) {
			n, _ := runtimeNode(t)
			hello := assistantRuntimeHello()
			if session.modes {
				hello["caps"].(map[string]any)["modes"] = true
			}
			runtime := dialRuntime(t, n, hello)
			const id, launcher = "session-modes-1", "runtime-profile"
			cwd := n.home
			if session.assistant {
				cwd = identity.AssistantDir(n.home)
				recordtest.Put(n.state, id, recordtest.Row{Cwd: cwd, RuntimeAssistant: true, AppMode: proto.ModeDefault})
			}
			if err := runtime.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{{
				SessionID: id, Cwd: cwd, Launcher: launcher, Status: proto.StatusIdle, PaneID: session.pane,
			}}}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "runtime row", func() bool { _, _, ok := n.runtimes.rowOf(id); return ok })
			if validID(id) || n.runtimeAssistant(id) != session.assistant {
				t.Fatalf("id %q: runtimeAssistant = %v, want %v for a non-UUID", id, n.runtimeAssistant(id), session.assistant)
			}
			if session.pane != "" && n.runtimes.sessionInPane(session.pane, n.ownPane) != id {
				t.Fatal("runtime pane was not registered")
			}

			for _, req := range []struct {
				name, launcher, from, code string
				leased                     bool
			}{
				{name: "different launcher", launcher: "another-profile", code: proto.CodeLauncherIncompatible},
				{name: "stale launcher", launcher: launcher, from: "another-profile", code: proto.CodeSwitchStale},
				{name: "own launcher", launcher: launcher},
				{name: "own launcher on runtime route", launcher: launcher, leased: true},
				{name: "no launcher"},
			} {
				t.Run(req.name, func(t *testing.T) {
					before, _ := recordtest.Get(n.state, id)
					calls := len(runtime.got("session.modes"))
					p := map[string]any{"session_id": id, "permission_mode": proto.ModeBypass, "effort": "high"}
					if req.launcher != "" {
						p["launcher"] = req.launcher
					}
					if req.from != "" {
						p["from"] = req.from
					}
					if req.leased {
						p["route"] = proto.SessionRouteRef{Kind: proto.SessionRouteRuntime, ID: runtimeRouteID("dsh", id)}
					}
					_, err := nodeCall(t, n, "session.modes", p)
					forwarded := runtime.got("session.modes")[calls:]
					code := req.code
					if code == "" && !session.modes && !session.assistant {
						code = proto.CodeModesUnsupported
					}
					if code != "" {
						var re *rpc.Error
						var data map[string]any
						if !errors.As(err, &re) || re.Code != code || json.Unmarshal(re.Data, &data) != nil || data["delivered"] != "none" {
							t.Errorf("session.modes error = %#v, want %s with delivered none", err, code)
						} else if _, readonly := data["dispatch_readonly"]; readonly { // these sessions may write (#46122)
							t.Errorf("the refusal calls a session that may write a read-only dispatch: %s", re.Data)
						}
						after, _ := recordtest.Get(n.state, id)
						if len(forwarded) != 0 || after.AppMode != before.AppMode || after.AppEffort != before.AppEffort || n.switching().Pending(id) != nil {
							t.Errorf("refusal forwarded %s or changed session settings", forwarded)
						}
						return
					}
					if err != nil || len(forwarded) != 1 {
						t.Fatalf("session.modes error = %v, runtime calls = %s, want one successful runtime call", err, forwarded)
					}
					if session.assistant {
						st, _ := recordtest.Get(n.state, id)
						if st.AppMode != proto.ModeBypass || st.AppEffort != "high" {
							t.Fatalf("assistant settings = %q, %q, want bypassPermissions, high", st.AppMode, st.AppEffort)
						}
					}
					var got struct {
						SessionID      string `json:"session_id"`
						PermissionMode string `json:"permission_mode"`
						Effort         string `json:"effort"`
						Assistant      bool   `json:"assistant"`
					}
					if err := json.Unmarshal(forwarded[0], &got); err != nil || got.SessionID != id || got.PermissionMode != proto.ModeBypass || got.Effort != "high" || got.Assistant != session.assistant {
						t.Fatalf("unexpected runtime request %s: %v", forwarded[0], err)
					}
				})
			}
		})
	}
}

// A runtime that queues its own model changes (Antigravity, #38181) gets queue and cancel_queued_model: the Claude
// terminal queue, which would answer that the session has no terminal, is not asked.
func TestRuntimeQueuedModelGoesToRuntime(t *testing.T) {
	n, _ := runtimeNode(t)
	hello := assistantRuntimeHello()
	hello["caps"].(map[string]any)["modes"], hello["caps"].(map[string]any)["model"] = true, true
	runtime := dialRuntime(t, n, hello)
	const id = "session-queue-1"
	if err := runtime.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{{SessionID: id, Cwd: n.home, Status: proto.StatusWorking}}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "runtime row", func() bool { _, _, ok := n.runtimes.rowOf(id); return ok })
	for _, p := range []map[string]any{{"model": "next-model", "queue": true}, {"cancel_queued_model": true}} {
		p["session_id"] = id
		if _, err := nodeCall(t, n, "session.modes", p); err != nil {
			t.Fatalf("session.modes %v: %v", p, err)
		}
	}
	var queued, cancel struct {
		Model  string `json:"model"`
		Cancel bool   `json:"cancel_queued_model"`
	}
	if got := runtime.got("session.modes"); len(got) != 2 || json.Unmarshal(got[0], &queued) != nil || queued.Model != "next-model" ||
		json.Unmarshal(got[1], &cancel) != nil || !cancel.Cancel || cancel.Model != "" {
		t.Fatalf("runtime got %s", got)
	}
}

func TestRuntimeInboxAssistantWithoutModes(t *testing.T) {
	n, _ := runtimeNode(t)
	host, conn := dialBuiltinAgyForInbox(t, n, "inbox-without-modes", map[string]any{"modes": false})
	const id = "inbox-without-modes"
	cwd := identity.AssistantDir(n.home)
	recordtest.Put(n.state, id, recordtest.Row{Cwd: cwd, Launcher: agyAgent, Origin: originInbox, OriginKnown: true, RuntimeAssistant: true, AppMode: proto.ModeDefault})
	n.runtimes.setSessions(conn, []proto.Session{{SessionID: id, Cwd: cwd, Launcher: agyAgent, Status: proto.StatusIdle}})

	_, err := nodeCall(t, n, "session.modes", map[string]any{
		"session_id": id, "launcher": agyAgent, "permission_mode": "acceptEdits", "effort": "high",
	})
	st, _ := recordtest.Get(n.state, id)
	if calls := host.got("session.modes"); err != nil || len(calls) != 1 || st.AppMode != "acceptEdits" || st.AppEffort != "high" {
		t.Fatalf("session.modes error = %v, runtime calls = %s, saved settings = %q, %q", err, calls, st.AppMode, st.AppEffort)
	}

	const rejected = "runtime_mode_rejected"
	host.mu.Lock()
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.modes" {
			return nil, &rpc.Error{Code: rejected, Message: "runtime rejected the mode"}
		}
		return map[string]any{"ok": true}, nil
	}
	host.mu.Unlock()

	_, err = nodeCall(t, n, "session.modes", map[string]any{
		"session_id": id, "launcher": agyAgent, "permission_mode": proto.ModeDefault, "effort": "low",
	})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rejected {
		t.Fatalf("session.modes error = %#v, want %s", err, rejected)
	}
	after, _ := recordtest.Get(n.state, id)
	if calls := host.got("session.modes"); len(calls) != 2 || after.AppMode != st.AppMode || after.AppEffort != st.AppEffort {
		t.Fatalf("runtime calls = %s, settings after refusal = %q, %q", calls, after.AppMode, after.AppEffort)
	}
}

func TestRuntimeSessionModesUnknownLauncher(t *testing.T) {
	n, _ := runtimeNode(t)
	hello := assistantRuntimeHello()
	hello["caps"].(map[string]any)["modes"] = true
	runtime := dialRuntime(t, n, hello)
	const id, launcher = "session-modes-unknown-launcher", "runtime-profile"
	if err := runtime.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{{
		SessionID: id, Cwd: n.home, Status: proto.StatusIdle,
	}}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "runtime row", func() bool { _, _, ok := n.runtimes.rowOf(id); return ok })
	if own, known := n.ownLauncher(id); known {
		t.Fatalf("session launcher = %q, want unknown", own)
	}

	for _, req := range []struct {
		name, from, code string
	}{
		{name: "launcher matches from", from: launcher},
		{name: "launcher differs from from", from: "another-profile", code: proto.CodeLauncherIncompatible},
		{name: "no from"},
	} {
		t.Run(req.name, func(t *testing.T) {
			before := len(runtime.got("session.modes"))
			_, err := nodeCall(t, n, "session.modes", map[string]any{
				"session_id": id, "launcher": launcher, "from": req.from, "permission_mode": proto.ModeBypass,
				"route": proto.SessionRouteRef{Kind: proto.SessionRouteRuntime, ID: runtimeRouteID("dsh", id)},
			})
			calls := len(runtime.got("session.modes")) - before
			if req.code == "" {
				if err != nil || calls != 1 {
					t.Fatalf("session.modes error = %v, runtime calls = %d, want one successful call", err, calls)
				}
				return
			}
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != req.code || calls != 0 {
				t.Fatalf("session.modes error = %#v, runtime calls = %d, want %s and no call", err, calls, req.code)
			}
		})
	}
}
