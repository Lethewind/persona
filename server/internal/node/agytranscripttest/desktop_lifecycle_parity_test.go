//go:build !windows

package agytranscripttest_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type herdrMock struct {
	mu            sync.Mutex
	agents        []map[string]any
	panes         []map[string]any
	tabs          []map[string]any
	spaces        []map[string]any
	renames       []map[string]any
	closedPanes   []string
	closes        []string // every herdr *.close method asked (pane, tab, workspace)
	created       []string // every tab.create / workspace.create asked
	sentText      []string
	sentKeys      []string
	startCommands []string
	nextPane      int
	paneMeta      map[string][2]string
	paneScreens   map[string]string
	onRename      func(p map[string]any) error
	onSendInput   func(paneID, text string)
}

func pollUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	if cond() {
		return
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", desc)
		case <-ticker.C:
			if cond() {
				return
			}
		}
	}
}

func parityRPCCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

func newDesktopParityNode(t *testing.T, m *herdrMock, withRuntime bool) (dir, agyDir string, call func(ctx context.Context, method string, params, out any) error) {
	t.Helper()
	home := newAgyFixtureHome(t, ".gemini/antigravity-cli")
	dir, agyDir = home.dir, home.agyDir
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", filepath.Join(dir, ".gemini", "antigravity"))

	sock := filepath.Join(dir, "herdr.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				line, err := bufio.NewReader(conn).ReadBytes('\n')
				if err != nil {
					return
				}
				var req struct {
					ID     any             `json:"id"`
					Method string          `json:"method"`
					Params json.RawMessage `json:"params"`
				}
				if json.Unmarshal(line, &req) != nil {
					return
				}
				var result any = map[string]any{}
				var rpcErr map[string]any
				var sendHook func(paneID, text string)
				var sendPane, sendTxt string
				m.mu.Lock()
				if strings.HasSuffix(req.Method, ".close") {
					m.closes = append(m.closes, req.Method)
				}
				switch req.Method {
				case "session.snapshot":
					result = map[string]any{
						"snapshot": map[string]any{
							"workspaces": m.spaces,
							"tabs":       m.tabs,
							"panes":      m.panes,
							"agents":     m.agents,
						},
					}
				case "workspace.list":
					result = map[string]any{"workspaces": m.spaces}
				case "tab.create", "workspace.create":
					m.created = append(m.created, req.Method)
					var p struct {
						Cwd string `json:"cwd"`
					}
					_ = json.Unmarshal(req.Params, &p)
					m.nextPane++
					n := m.nextPane + 1
					paneID := "w1:p" + string(rune('0'+n))
					tabID := "w1:t" + string(rune('0'+n))
					wsID := "w1"
					if m.paneMeta == nil {
						m.paneMeta = map[string][2]string{}
					}
					m.paneMeta[paneID] = [2]string{tabID, p.Cwd}
					result = map[string]any{
						"workspace": map[string]any{"workspace_id": wsID, "cwd": p.Cwd},
						"tab":       map[string]any{"tab_id": tabID},
						"root_pane": map[string]any{"pane_id": paneID},
					}
				case "pane.process_info":
					var p struct {
						PaneID string `json:"pane_id"`
					}
					_ = json.Unmarshal(req.Params, &p)
					var fg []any
					for _, a := range m.agents {
						if a["pane_id"] == p.PaneID {
							if pid, ok := a["foreground_pid"].(int); ok && pid > 0 {
								fg = append(fg, map[string]any{"pid": pid, "name": "agy", "argv0": "agy"})
							}
						}
					}
					if len(fg) == 0 {
						fg = []any{map[string]any{"name": "zsh", "argv0": "zsh", "argv": []string{"zsh"}}}
					}
					result = map[string]any{
						"process_info": map[string]any{
							"shell_pid":            0,
							"foreground_processes": fg,
						},
					}
				case "pane.send_text", "pane.send_input":
					var p struct {
						PaneID string `json:"pane_id"`
						Text   string `json:"text"`
						Input  string `json:"input"`
					}
					_ = json.Unmarshal(req.Params, &p)
					txt := p.Text
					if txt == "" {
						txt = p.Input
					}
					m.sentText = append(m.sentText, txt)
					var scriptContent string
					if idx := strings.Index(txt, "/"); idx >= 0 {
						path := strings.Trim(strings.Fields(txt[idx:])[0], "'\"")
						if raw, err := os.ReadFile(path); err == nil {
							scriptContent = string(raw)
							m.startCommands = append(m.startCommands, scriptContent)
						}
					}
					sendHook, sendPane, sendTxt = m.onSendInput, p.PaneID, txt+"\n"+scriptContent
				case "agent.rename":
					var p map[string]any
					_ = json.Unmarshal(req.Params, &p)
					m.renames = append(m.renames, p)
					if m.onRename != nil {
						if err := m.onRename(p); err != nil {
							rpcErr = map[string]any{"code": "rename_failed", "message": err.Error()}
						}
					}
					if rpcErr == nil {
						target, _ := p["target"].(string)
						name, _ := p["name"].(string)
						for _, a := range m.agents {
							if a["pane_id"] == target {
								a["name"] = name
							}
						}
					}
				case "agent.get":
					var p struct {
						Target string `json:"target"`
					}
					_ = json.Unmarshal(req.Params, &p)
					found := false
					for _, a := range m.agents {
						if a["pane_id"] == p.Target {
							result = map[string]any{"agent": a}
							found = true
							break
						}
					}
					if !found {
						rpcErr = map[string]any{"code": "agent_not_found", "message": "no agent in pane"}
					}
				case "pane.read":
					var p struct {
						PaneID string `json:"pane_id"`
					}
					_ = json.Unmarshal(req.Params, &p)
					text := "> \n? for shortcuts"
					if s, ok := m.paneScreens[p.PaneID]; ok {
						text = s
					}
					result = map[string]any{"read": map[string]any{"text": text}}
				case "pane.send_keys":
					var p struct {
						PaneID string `json:"pane_id"`
					}
					_ = json.Unmarshal(req.Params, &p)
					m.sentKeys = append(m.sentKeys, p.PaneID)
					result = map[string]any{"ok": true}
				case "agent.prompt":
					var p struct {
						Target string `json:"target"`
					}
					_ = json.Unmarshal(req.Params, &p)
					for _, a := range m.agents {
						if a["pane_id"] == p.Target {
							a["agent_status"] = proto.StatusWorking
						}
					}
					result = map[string]any{"ok": true}
				case "pane.close":
					var p struct {
						PaneID string `json:"pane_id"`
					}
					_ = json.Unmarshal(req.Params, &p)
					m.closedPanes = append(m.closedPanes, p.PaneID)
					result = map[string]any{"ok": true}
				}
				var resp map[string]any
				if rpcErr != nil {
					resp = map[string]any{"id": req.ID, "error": rpcErr}
				} else {
					resp = map[string]any{"id": req.ID, "result": result}
				}
				b, _ := json.Marshal(resp)
				m.mu.Unlock()
				_, _ = conn.Write(append(b, '\n'))
				if sendHook != nil {
					sendHook(sendPane, sendTxt)
				}
			}(c)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		wg.Wait()
	})

	opts := nodeRPCOptions{peerName: "parity-manager", callTimeout: 20 * time.Second}
	if withRuntime {
		cfg := node.LocalConfig{
			DataDir:     dir,
			AttachPath:  filepath.Join(dir, "attach.sock"),
			HookPath:    filepath.Join(dir, "node.sock"),
			RuntimePath: filepath.Join(dir, "runtime.sock"),
		}
		opts.serve = func(ctx context.Context, host *node.Node, device net.Conn) error {
			return node.ServeStandalone(ctx, host, cfg, device, device)
		}
	}
	rpc := startNodeRPC(t, opts)
	call = rpc.callContext
	return dir, agyDir, call
}

type fakeRuntimeConn struct {
	peer   *rpc.Peer
	conn   net.Conn
	mu     sync.Mutex
	calls  map[string][]json.RawMessage
	answer func(method string, raw json.RawMessage) (any, error)
}

func (f *fakeRuntimeConn) got(method string) []json.RawMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]json.RawMessage, len(f.calls[method]))
	copy(out, f.calls[method])
	return out
}

func dialFakeRuntime(t *testing.T, rtSock, peerName string, hello map[string]any, sessions []any, answer func(method string, raw json.RawMessage) (any, error)) *fakeRuntimeConn {
	t.Helper()
	var conn net.Conn
	pollUntil(t, 5*time.Second, "dial runtime.sock", func() bool {
		var err error
		conn, err = net.Dial("unix", rtSock)
		return err == nil
	})
	fc := &fakeRuntimeConn{conn: conn, calls: map[string][]json.RawMessage{}, answer: answer}
	rtPeer := rpc.New(peerName, conn)
	fc.peer = rtPeer
	rtPeer.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		fc.mu.Lock()
		fc.calls[method] = append(fc.calls[method], append(json.RawMessage(nil), raw...))
		fn := fc.answer
		fc.mu.Unlock()
		if fn != nil {
			return fn(method, raw)
		}
		return map[string]any{"ok": true}, nil
	}
	rtCtx, rtCancel := context.WithCancel(t.Context())
	go func() { _ = rtPeer.Serve(rtCtx, conn) }()
	t.Cleanup(func() {
		rtCancel()
		_ = conn.Close()
	})
	if err := rtPeer.Call(rtCtx, "runtime.hello", hello, nil); err != nil {
		t.Fatalf("%s runtime.hello: %v", peerName, err)
	}
	if sessions != nil {
		if err := rtPeer.Notify("runtime.sessions", map[string]any{"sessions": sessions}); err != nil {
			t.Fatalf("%s runtime.sessions: %v", peerName, err)
		}
		// Notify waits for the write, not for the node's runtime reader to handle the event. The manager call that
		// follows travels over another connection and can otherwise see this runtime before sessionsListed is set,
		// refusing an unlisted session as runtime_away. The reader handles events synchronously before starting the
		// next request, so any reply to this following request proves the list was processed. An RPC error reply is
		// as good as a success here; only a transport failure means there is no ordering proof.
		barrierCtx, stopBarrier := context.WithTimeout(rtCtx, 5*time.Second)
		err := rtPeer.Call(barrierCtx, "runtime.package", map[string]any{"name": ""}, nil)
		stopBarrier()
		if err != nil {
			var rpcErr *rpc.Error
			if !errors.As(err, &rpcErr) {
				t.Fatalf("%s runtime.sessions barrier: %v", peerName, err)
			}
		}
	}
	return fc
}

func desktopHello(runtimeID, instance, dataDir string, reversibleClose, probeOwner bool) map[string]any {
	return map[string]any{
		"runtime":  runtimeID,
		"agent":    "antigravity-desktop",
		"name":     "Antigravity Desktop",
		"version":  "test",
		"instance": instance,
		"data_dir": dataDir,
		"caps": map[string]any{
			"start":            true,
			"send":             true,
			"interrupt":        true,
			"rename":           true,
			"close":            true,
			"reversible_close": reversibleClose,
			"archive":          true,
			"verify_session":   true,
			"probe_owner":      probeOwner,
			"resolve_call":     true,
		},
	}
}

func listedSessions(t *testing.T, call func(context.Context, string, any, any) error) map[string]proto.Session {
	t.Helper()
	var list struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := call(nil, "sessions.list", map[string]any{"refresh": true}, &list); err != nil {
		t.Fatalf("sessions.list: %v", err)
	}
	out := make(map[string]proto.Session, len(list.Sessions))
	for _, s := range list.Sessions {
		out[s.SessionID] = s
	}
	return out
}

func TestRetireGuardedReversibleRuntimeOnly(t *testing.T) {
	const (
		deskSID = "desktop-agy-11111111-2222-4333-8444-555555555555"
		acpSID  = "agy-11111111-2222-4333-8444-555555555555"
	)
	dir, _, call := newDesktopParityNode(t, &herdrMock{}, true)
	rtSock := filepath.Join(dir, "runtime.sock")
	now := time.Now().UTC().Truncate(time.Second)

	desk := dialFakeRuntime(t, rtSock, "desk", desktopHello("antigravity-desktop", "desk-1", filepath.Join(dir, "desk"), true, true), []any{
		map[string]any{
			"session_id": deskSID, "agent": "antigravity-desktop", "cwd": "/w/app",
			"status": "idle", "rev": 7, "updated_at": now.Format(time.RFC3339Nano),
		},
	}, nil)
	acp := dialFakeRuntime(t, rtSock, "acp", map[string]any{
		"runtime": "antigravity-acp", "agent": "agy", "name": "Antigravity", "version": "test",
		"caps": map[string]any{"close": true, "send": true},
	}, []any{
		map[string]any{
			"session_id": acpSID, "agent": "agy", "cwd": "/w/app",
			"status": "idle", "rev": 4, "updated_at": now.Format(time.RFC3339Nano),
		},
	}, nil)

	pollUntil(t, 5*time.Second, "both runtime rows listed", func() bool {
		rows := listedSessions(t, call)
		return rows[deskSID].SessionID == deskSID && rows[acpSID].SessionID == acpSID
	})

	// 1. Irreversible ACP runtime (caps.reversible_close=false) must refuse without calling session.close.
	if err := call(nil, "session.retire_guarded", map[string]any{
		"session_id": acpSID, "runtime_only": true, "stop_cause": proto.StopIdle,
		"has_expected_rev": true, "expected_rev": 4, "expected_updated_at": now.Format(time.RFC3339Nano),
	}, nil); parityRPCCode(err) != "not_retirable" {
		t.Fatalf("irreversible runtime retire_guarded err = %v, want not_retirable", err)
	}
	if len(acp.got("session.close")) != 0 {
		t.Fatalf("irreversible runtime received session.close: %v", acp.got("session.close"))
	}

	// 2. Stale expected_rev must refuse without calling session.close.
	if err := call(nil, "session.retire_guarded", map[string]any{
		"session_id": deskSID, "runtime_only": true, "stop_cause": proto.StopIdle,
		"has_expected_rev": true, "expected_rev": 6, "expected_updated_at": now.Format(time.RFC3339Nano),
	}, nil); parityRPCCode(err) != "not_retirable" {
		t.Fatalf("stale rev retire_guarded err = %v, want not_retirable", err)
	}
	if len(desk.got("session.close")) != 0 {
		t.Fatalf("stale rev called session.close: %v", desk.got("session.close"))
	}

	// 2b. R10-09 + Astra P2-05: Guarded terminal retirement (runtime_only=false, close_terminal=true, expected_pane_id set)
	// exercises ownership-class routing past close_terminal precheck and must never fall through to Desktop session.close.
	if err := call(nil, "session.retire_guarded", map[string]any{
		"session_id": deskSID, "runtime_only": false, "close_terminal": true, "expected_pane_id": "w1:p99", "stop_cause": proto.StopIdle,
		"has_expected_rev": true, "expected_rev": 7, "expected_updated_at": now.Format(time.RFC3339Nano),
	}, nil); err == nil {
		t.Fatal("guarded terminal retirement unexpectedly succeeded via Desktop runtime fallback")
	}
	if len(desk.got("session.close")) != 0 {
		t.Fatalf("guarded terminal retirement called desktop session.close: %v", desk.got("session.close"))
	}

	// 3. Matching rev + reversible_close=true calls session.close with idle_retire + CAS fields.
	var reply struct {
		Closed        bool `json:"closed"`
		GuardVerified bool `json:"guard_verified"`
	}
	if err := call(nil, "session.retire_guarded", map[string]any{
		"session_id": deskSID, "runtime_only": true, "stop_cause": proto.StopIdle,
		"has_expected_rev": true, "expected_rev": 7, "expected_updated_at": now.Format(time.RFC3339Nano),
	}, &reply); err != nil {
		t.Fatalf("reversible desktop retire_guarded failed: %v", err)
	}
	if !reply.Closed || !reply.GuardVerified {
		t.Fatalf("reply = %+v, want closed=true guard_verified=true", reply)
	}
	closes := desk.got("session.close")
	if len(closes) != 1 {
		t.Fatalf("desktop session.close calls = %d, want 1", len(closes))
	}
	var sent map[string]any
	if err := json.Unmarshal(closes[0], &sent); err != nil {
		t.Fatal(err)
	}
	if sent["idle_retire"] != true || sent["expected_rev"] != float64(7) || sent["expected_updated_at"] != now.Format(time.RFC3339Nano) {
		t.Fatalf("desktop session.close payload = %v", sent)
	}

	// 4. Explicit expected_rev=0 is preserved in session.close JSON payload (Carbon P2b1 P2-1).
	const zeroSID = "desktop-agy-11111111-2222-4333-8444-555555555556"
	if err := desk.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []any{
			map[string]any{"session_id": zeroSID, "agent": "antigravity-desktop", "cwd": "/w/app", "status": "idle", "rev": 0, "updated_at": now.Format(time.RFC3339Nano)},
		},
	}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "zero-rev row listed", func() bool {
		return listedSessions(t, call)[zeroSID].SessionID == zeroSID
	})
	if err := call(nil, "session.retire_guarded", map[string]any{
		"session_id": zeroSID, "runtime_only": true, "stop_cause": proto.StopIdle,
		"has_expected_rev": true, "expected_rev": 0, "expected_updated_at": now.Format(time.RFC3339Nano),
	}, &reply); err != nil {
		t.Fatalf("zero-rev retire_guarded failed: %v", err)
	}
	closes = desk.got("session.close")
	if len(closes) != 2 {
		t.Fatalf("desktop session.close calls = %d, want 2", len(closes))
	}
	var sentZero map[string]any
	if err := json.Unmarshal(closes[1], &sentZero); err != nil {
		t.Fatal(err)
	}
	if v, ok := sentZero["expected_rev"]; !ok || v != float64(0) {
		t.Fatalf("zero-rev session.close payload omitted expected_rev=0: %v", sentZero)
	}
}

// A runtime_only retirement (the assistant's automatic guarded retirement, #36054) never closes or quits a session's
// pane, even when its runtime also lists that session as closeable and reversible: the Agent's terminal stays (#4754).
func TestRetireGuardedRuntimeOnlyKeepsAPane(t *testing.T) {
	const (
		conv   = "11111111-2222-4333-8444-5555555555cd"
		paneID = "w1:p1"
		sid    = "agy-w1-p1"                                // the session id the node gives the herdr pane
		marker = "agy-99999999-2222-4333-8444-5555555555ef" // listed with sid: once shown, the runtime owns sid too
	)
	m := &herdrMock{}
	dir, agyDir, call := newDesktopParityNode(t, m, true)
	m.mu.Lock()
	m.agents = []map[string]any{{
		"agent": "agy", "agent_status": proto.StatusIdle, "pane_id": paneID, "tab_id": "w1:t1", "workspace_id": "w1", "cwd": dir, "name": "agy",
		"agent_session": map[string]any{"kind": "id", "value": conv, "source": "herdr:antigravity_cli", "agent": "agy"},
	}}
	m.mu.Unlock()
	now := time.Now().UTC().Truncate(time.Second).Format(time.RFC3339Nano)
	row := func(id string) map[string]any {
		return map[string]any{"session_id": id, "agent": "agy", "cwd": dir, "status": "idle", "rev": 3, "updated_at": now}
	}
	rt := dialFakeRuntime(t, filepath.Join(dir, "runtime.sock"), "agy-acp", map[string]any{
		"runtime": "agy", "agent": "agy", "name": "Antigravity", "version": "test", "data_dir": agyDir,
		"caps": map[string]any{"send": true, "close": true, "reversible_close": true},
	}, []any{row(sid), row(marker)}, nil)
	pollUntil(t, 5*time.Second, "pane row and the runtime's list", func() bool {
		rows := listedSessions(t, call)
		return rows[sid].PaneID == paneID && rows[marker].SessionID == marker
	})
	for _, closeTerminal := range []bool{false, true} {
		err := call(nil, "session.retire_guarded", map[string]any{
			"session_id": sid, "runtime_only": true, "close_terminal": closeTerminal, "stop_cause": proto.StopIdle,
			"has_expected_rev": true, "expected_rev": 3, "expected_updated_at": now,
		}, nil)
		if parityRPCCode(err) != "not_retirable" {
			t.Fatalf("runtime_only retire_guarded of pane session (close_terminal=%v) err = %v, want not_retirable", closeTerminal, err)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.closes) != 0 || len(m.sentText) != 0 || len(rt.got("session.close")) != 0 {
		t.Fatalf("runtime_only retirement touched the pane: herdr closes %v, typed %q, runtime session.close %d", m.closes, m.sentText, len(rt.got("session.close")))
	}
}

func TestDesktopSupersededConnRemovedAtomicallyOnHello(t *testing.T) {
	const sid = "desktop-agy-22222222-3333-4444-8555-666666666666"
	dir, _, call := newDesktopParityNode(t, &herdrMock{}, true)
	rtSock := filepath.Join(dir, "runtime.sock")
	deskDir := filepath.Join(dir, "desk-inst")

	rt1 := dialFakeRuntime(t, rtSock, "desk-1", desktopHello("antigravity-desktop", "same-inst", deskDir, true, true), []any{
		map[string]any{"session_id": sid, "agent": "antigravity-desktop", "cwd": "/w/app", "status": "idle"},
	}, nil)
	pollUntil(t, 5*time.Second, "rt1 listed", func() bool {
		return listedSessions(t, call)[sid].SessionID == sid
	})

	// Dial replacement conn2 with the same instance; hello supersedes conn1 atomically before conn2 lists anything.
	rt2 := dialFakeRuntime(t, rtSock, "desk-2", desktopHello("antigravity-desktop", "same-inst", deskDir, true, true), nil, nil)
	if err := call(nil, "session.send", map[string]any{"session_id": sid, "text": "after-hello"}, nil); err == nil {
		t.Fatal("session.send unexpectedly succeeded against superseded conn1 before conn2 listed")
	}
	if len(rt1.got("session.send")) != 0 {
		t.Fatalf("superseded conn1 received session.send: %v", rt1.got("session.send"))
	}

	// Once conn2 publishes the session, sends route cleanly to conn2 and never to conn1.
	if err := rt2.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []any{map[string]any{"session_id": sid, "agent": "antigravity-desktop", "cwd": "/w/app", "status": "idle"}},
	}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "rt2 listed", func() bool {
		return listedSessions(t, call)[sid].SessionID == sid
	})
	if err := call(nil, "session.send", map[string]any{"session_id": sid, "text": "on-conn2"}, nil); err != nil {
		t.Fatalf("session.send on replacement conn2: %v", err)
	}
	if len(rt1.got("session.send")) != 0 || len(rt2.got("session.send")) != 1 {
		t.Fatalf("send counts rt1=%d rt2=%d, want 0, 1", len(rt1.got("session.send")), len(rt2.got("session.send")))
	}
}

func TestDesktopDataDirInvalidatesCachedInventory(t *testing.T) {
	const sid = "desktop-agy-33333333-4444-4555-8666-777777777777"
	dir, _, call := newDesktopParityNode(t, &herdrMock{}, true)
	rtSock := filepath.Join(dir, "runtime.sock")
	dirA, dirB := filepath.Join(dir, "profile-a"), filepath.Join(dir, "profile-b")

	rt := dialFakeRuntime(t, rtSock, "desk-switch", desktopHello("antigravity-desktop", "desk-switch", dirA, true, true), []any{
		map[string]any{"session_id": sid, "agent": "antigravity-desktop", "cwd": "/w/a", "status": "idle"},
	}, nil)
	pollUntil(t, 5*time.Second, "profile A listed", func() bool {
		return listedSessions(t, call)[sid].SessionID == sid
	})

	// Emitting runtime.data_dir for profile B must immediately drop profile A's cached inventory.
	if err := rt.peer.Notify("runtime.data_dir", map[string]any{"data_dir": dirB}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "profile A invalidated", func() bool {
		return listedSessions(t, call)[sid].SessionID == ""
	})

	// Mutations before profile B lists must fail closed with runtime_away and reach zero companion handlers.
	for _, method := range []string{"session.send", "session.archive", "session.close", "session.rename"} {
		err := call(nil, method, map[string]any{"session_id": sid, "text": "x", "title": "y"}, nil)
		if parityRPCCode(err) != "runtime_away" {
			t.Fatalf("%s before profile B list: err=%v, want runtime_away", method, err)
		}
		if len(rt.got(method)) != 0 {
			t.Fatalf("%s reached companion before profile B list", method)
		}
	}

	// Once profile B publishes its own inventory, mutations succeed cleanly.
	if err := rt.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []any{map[string]any{"session_id": sid, "agent": "antigravity-desktop", "cwd": "/w/b", "status": "idle"}},
	}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "profile B listed", func() bool {
		return listedSessions(t, call)[sid].SessionID == sid
	})
	if err := call(nil, "session.send", map[string]any{"session_id": sid, "text": "hello-b"}, nil); err != nil {
		t.Fatalf("session.send after profile B listed: %v", err)
	}
	if len(rt.got("session.send")) != 1 {
		t.Fatalf("send count after profile B listed = %d, want 1", len(rt.got("session.send")))
	}
}

func TestDesktopOwnershipAmbiguityAndUnlistedProbing(t *testing.T) {
	const (
		dupSID      = "desktop-agy-44444444-5555-4666-8777-888888888888"
		unlistedSID = "desktop-agy-55555555-6666-4777-8888-999999999999"
	)
	dir, _, call := newDesktopParityNode(t, &herdrMock{}, true)
	rtSock := filepath.Join(dir, "runtime.sock")

	row := []any{map[string]any{"session_id": dupSID, "agent": "antigravity-desktop", "cwd": "/w/app", "status": "idle"}}
	var mu sync.Mutex
	rt2Verified := false
	unarchiveUnsupported := false
	rt1 := dialFakeRuntime(t, rtSock, "desk-a", desktopHello("antigravity-desktop", "desk-a", filepath.Join(dir, "a"), true, true), row, func(method string, _ json.RawMessage) (any, error) {
		mu.Lock()
		unsup := unarchiveUnsupported
		mu.Unlock()
		if method == "session.verify" {
			return map[string]any{"active": false, "exists": true, "verified": true, "session_id": unlistedSID}, nil
		}
		if method == "session.unarchive" && unsup {
			return nil, &rpc.Error{Code: "unsupported", Message: "LS lacks UpdateConversation"}
		}
		return map[string]any{"ok": true}, nil
	})
	rt2 := dialFakeRuntime(t, rtSock, "desk-b", desktopHello("antigravity-desktop-2", "desk-b", filepath.Join(dir, "b"), true, true), row, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.verify" {
			mu.Lock()
			v := rt2Verified
			mu.Unlock()
			return map[string]any{"active": false, "exists": false, "verified": v, "session_id": unlistedSID}, nil
		}
		return map[string]any{"ok": true}, nil
	})

	pollUntil(t, 5*time.Second, "both desktop companions list duplicate session", func() bool {
		err := call(nil, "session.items", map[string]any{"session_id": dupSID}, nil)
		return parityRPCCode(err) == "runtime_ambiguous"
	})

	// Duplicate owners must fail closed with runtime_ambiguous across ordinary calls and leased routes.
	for _, method := range []string{"session.items", "session.send", "session.interrupt", "session.archive", "session.close", "session.rename"} {
		err := call(nil, method, map[string]any{"session_id": dupSID, "text": "hi", "title": "t"}, nil)
		if parityRPCCode(err) != "runtime_ambiguous" {
			t.Fatalf("%s with duplicate desktop owners: err=%v, want runtime_ambiguous", method, err)
		}
	}
	if err := call(nil, "session.send", map[string]any{
		"session_id": dupSID,
		"text":       "leased",
		"route":      proto.SessionRouteRef{Kind: proto.SessionRouteRuntime, ID: proto.SessionRouteID("antigravity-desktop/" + dupSID)},
	}, nil); parityRPCCode(err) != "runtime_ambiguous" {
		t.Fatalf("leased route send with duplicate owners: err=%v, want runtime_ambiguous", err)
	}

	// Unlisted Desktop session: unverified peer 2 forces runtime_ambiguous.
	if err := call(nil, "session.archive", map[string]any{"session_id": unlistedSID}, nil); parityRPCCode(err) != "runtime_ambiguous" {
		t.Fatalf("unverified peer probe: err=%v, want runtime_ambiguous", err)
	}

	// When peer 2 confirms definitive absence (verified: true, exists: false), archive routes uniquely to rt1.
	mu.Lock()
	rt2Verified = true
	mu.Unlock()
	if err := call(nil, "session.archive", map[string]any{"session_id": unlistedSID}, nil); err != nil {
		t.Fatalf("uniquely verified unlisted archive failed: %v", err)
	}
	if len(rt1.got("session.archive")) != 1 || len(rt2.got("session.archive")) != 0 {
		t.Fatalf("archive counts rt1=%d rt2=%d, want 1, 0", len(rt1.got("session.archive")), len(rt2.got("session.archive")))
	}

	// Desktop archive RPC returning code="unsupported" maps cleanly to native="unsupported".
	mu.Lock()
	unarchiveUnsupported = true
	mu.Unlock()
	var archRes struct {
		Native string `json:"native"`
	}
	if err := call(nil, "session.unarchive", map[string]any{"session_id": unlistedSID}, &archRes); err != nil {
		t.Fatalf("unsupported unarchive returned error: %v", err)
	}
	if archRes.Native != "unsupported" {
		t.Fatalf("unsupported unarchive result = %+v, want native=unsupported", archRes)
	}
}

func TestDesktopVerifiedNegativeProbeAndProfileSwitchR10(t *testing.T) {
	const sid = "desktop-agy-66666666-7777-4888-8999-aaaaaaaaaaaa"
	dir, _, call := newDesktopParityNode(t, &herdrMock{}, true)
	rtSock := filepath.Join(dir, "runtime.sock")
	dirA1, dirA2, dirB := filepath.Join(dir, "a1"), filepath.Join(dir, "a2"), filepath.Join(dir, "b")

	var mu sync.Mutex
	rt1Exists := true
	probeStarted := make(chan struct{}, 1)
	probeGate := make(chan struct{})
	gateOn := false

	rt1 := dialFakeRuntime(t, rtSock, "desk-a", desktopHello("antigravity-desktop", "desk-a", dirA1, true, true), []any{
		map[string]any{"session_id": sid, "agent": "antigravity-desktop", "cwd": "/w/a", "status": "idle"},
	}, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.verify" {
			mu.Lock()
			ex := rt1Exists
			mu.Unlock()
			return map[string]any{"active": false, "exists": ex, "verified": true, "session_id": sid}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	rt2 := dialFakeRuntime(t, rtSock, "desk-b", desktopHello("antigravity-desktop-2", "desk-b", dirB, true, true), []any{}, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.verify" {
			mu.Lock()
			gated, ch := gateOn, probeGate
			mu.Unlock()
			if gated {
				select {
				case probeStarted <- struct{}{}:
				default:
				}
				<-ch
			}
			return map[string]any{"active": false, "exists": false, "verified": true, "session_id": sid}, nil
		}
		return map[string]any{"ok": true}, nil
	})

	pollUntil(t, 5*time.Second, "rt1 owns session", func() bool {
		return listedSessions(t, call)[sid].SessionID == sid
	})

	// 1. R10-07: Two ready Desktop companions where rt1 lists sid and rt2 confirms verified absence
	// must route every write/read/leased method cleanly to rt1 (never false runtime_ambiguous).
	for _, method := range []string{"session.archive", "session.unarchive", "session.rename", "session.send", "session.interrupt"} {
		if err := call(nil, method, map[string]any{"session_id": sid, "text": "ok", "title": "Renamed"}, nil); err != nil {
			t.Fatalf("%s failed with verified negative peer: %v", method, err)
		}
		if len(rt1.got(method)) != 1 || len(rt2.got(method)) != 0 {
			t.Fatalf("%s counts rt1=%d rt2=%d, want 1, 0", method, len(rt1.got(method)), len(rt2.got(method)))
		}
		if method == "session.unarchive" {
			// Real Desktop companion republishes the unarchived session on session.unarchive.
			if err := rt1.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{
				map[string]any{"session_id": sid, "agent": "antigravity-desktop", "cwd": "/w/a", "status": "idle"},
			}}); err != nil {
				t.Fatal(err)
			}
			pollUntil(t, 5*time.Second, "rt1 re-lists sid after unarchive", func() bool {
				return listedSessions(t, call)[sid].SessionID == sid
			})
		}
	}
	if err := call(nil, "session.send", map[string]any{
		"session_id": sid,
		"text":       "leased-ok",
		"route":      proto.SessionRouteRef{Kind: proto.SessionRouteRuntime, ID: proto.SessionRouteID("antigravity-desktop/" + sid)},
	}, nil); err != nil {
		t.Fatalf("leased route send failed with verified negative peer: %v", err)
	}
	if len(rt1.got("session.send")) != 2 || len(rt2.got("session.send")) != 0 {
		t.Fatalf("leased send counts rt1=%d rt2=%d, want 2, 0", len(rt1.got("session.send")), len(rt2.got("session.send")))
	}
	if err := call(nil, "session.close", map[string]any{"session_id": sid}, nil); err != nil {
		t.Fatalf("session.close failed with verified negative peer: %v", err)
	}
	if len(rt1.got("session.close")) != 1 || len(rt2.got("session.close")) != 0 {
		t.Fatalf("close counts rt1=%d rt2=%d, want 1, 0", len(rt1.got("session.close")), len(rt2.got("session.close")))
	}

	// Re-list sid on rt1 before testing mid-probe profile switch and absence.
	if err := rt1.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []any{map[string]any{"session_id": sid, "agent": "antigravity-desktop", "cwd": "/w/a", "status": "idle"}},
	}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "rt1 re-listed sid", func() bool {
		return listedSessions(t, call)[sid].SessionID == sid
	})

	// 2. R10-08 + Carbon P2b1 P1-1: If rt1 switches profile while rt2's session.verify probe is suspended,
	// the stale pre-switch dispatch must be rejected instead of landing on rt1's new profile.
	mu.Lock()
	gateOn = true
	mu.Unlock()
	errCh := make(chan error, 1)
	go func() {
		errCh <- call(nil, "session.archive", map[string]any{"session_id": sid}, nil)
	}()
	select {
	case <-probeStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("rt2 did not receive session.verify probe")
	}
	if err := rt1.peer.Notify("runtime.data_dir", map[string]any{"data_dir": dirA2}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "rt1 profile A1 invalidated", func() bool {
		return listedSessions(t, call)[sid].SessionID == ""
	})
	if err := rt1.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []any{map[string]any{"session_id": sid, "agent": "antigravity-desktop", "cwd": "/w/a2", "status": "idle"}},
	}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "rt1 profile A2 listed", func() bool {
		return listedSessions(t, call)[sid].SessionID == sid
	})
	close(probeGate)
	if err := <-errCh; err == nil {
		t.Fatal("stale session.archive across profile switch unexpectedly succeeded")
	} else if code := parityRPCCode(err); code != "runtime_away" && code != "runtime_ambiguous" {
		t.Fatalf("stale session.archive across profile switch err = %v, want runtime_away or runtime_ambiguous", err)
	}
	if len(rt1.got("session.archive")) != 1 {
		t.Fatalf("stale session.archive reached rt1 after profile switch: count=%d want 1", len(rt1.got("session.archive")))
	}

	// 3. Carbon P2b1 P1-2: If rt1 unlists sid while rt2's session.verify probe is suspended during a leased route send
	// (so all Desktop peers confirm absence), validateDesktopOwner returns runtime_away (never runtime_ambiguous).
	probeGate2 := make(chan struct{})
	mu.Lock()
	probeGate = probeGate2
	gateOn = true
	mu.Unlock()
	errCh2 := make(chan error, 1)
	go func() {
		errCh2 <- call(nil, "session.send", map[string]any{
			"session_id": sid,
			"text":       "gone-mid-probe",
			"route":      proto.SessionRouteRef{Kind: proto.SessionRouteRuntime, ID: proto.SessionRouteID("antigravity-desktop/" + sid)},
		}, nil)
	}()
	select {
	case <-probeStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("rt2 did not receive second session.verify probe")
	}
	mu.Lock()
	rt1Exists = false
	mu.Unlock()
	if err := rt1.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{}}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "rt1 unlisted mid-probe", func() bool {
		return listedSessions(t, call)[sid].SessionID == ""
	})
	close(probeGate2)
	if err := <-errCh2; parityRPCCode(err) != "runtime_away" {
		t.Fatalf("leased send when all Desktop peers confirm absence mid-probe: err=%v, want runtime_away", err)
	}
	if len(rt1.got("session.send")) != 2 {
		t.Fatalf("mid-probe gone leased send unexpectedly reached rt1: count=%d want 2", len(rt1.got("session.send")))
	}
}

func TestDesktopR11ProbeOrderDisconnectAllNegativeAndSharedReads(t *testing.T) {
	const (
		sid         = "desktop-agy-77777777-8888-4999-8aaa-bbbbbbbbbbbb"
		unlistedSID = "desktop-agy-88888888-9999-4aaa-8bbb-cccccccccccc"
	)
	dir, _, call := newDesktopParityNode(t, &herdrMock{}, true)
	rtSock := filepath.Join(dir, "runtime.sock")
	dirA1, dirA2, dirB := filepath.Join(dir, "r11-a1"), filepath.Join(dir, "r11-a2"), filepath.Join(dir, "r11-b")

	// 1. Astra P1-05 (reverse probe order: B dialed FIRST with lower serial, A dialed SECOND and owns sid):
	// B is probed FIRST and blocks; A switches dirA1 -> dirA2 and re-lists sid while B is blocked.
	// Upfront atomic generation snapshot must reject stale dispatch with runtime_away (0 calls to A2).
	var mu sync.Mutex
	bGateOn := false
	bProbeStarted := make(chan struct{}, 1)
	bProbeGate := make(chan struct{})
	bDropConn := false
	var bConn net.Conn
	rtB := dialFakeRuntime(t, rtSock, "desk-b-first", desktopHello("antigravity-desktop-b", "desk-b-first", dirB, true, true), []any{}, func(method string, raw json.RawMessage) (any, error) {
		if method == "session.verify" {
			var p struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			gated, ch, drop, c := bGateOn, bProbeGate, bDropConn, bConn
			mu.Unlock()
			if drop && c != nil {
				_ = c.Close()
				return nil, errors.New("disconnected")
			}
			if gated {
				select {
				case bProbeStarted <- struct{}{}:
				default:
				}
				<-ch
			}
			return map[string]any{"active": false, "exists": false, "verified": true, "session_id": p.SessionID}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	mu.Lock()
	bConn = rtB.conn
	mu.Unlock()

	aItemsGateOn := false
	aItemsStarted := make(chan struct{}, 1)
	aItemsGate := make(chan struct{})
	aGenTag := "A1"
	rtA := dialFakeRuntime(t, rtSock, "desk-a-second", desktopHello("antigravity-desktop", "desk-a-second", dirA1, true, true), []any{
		map[string]any{"session_id": sid, "agent": "antigravity-desktop", "cwd": "/w/a1", "status": "idle"},
	}, func(method string, raw json.RawMessage) (any, error) {
		if method == "session.verify" {
			var p struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(raw, &p)
			if p.SessionID == unlistedSID {
				return map[string]any{"active": false, "exists": false, "verified": true, "session_id": p.SessionID}, nil
			}
			return map[string]any{"active": false, "exists": true, "verified": true, "session_id": p.SessionID}, nil
		}
		if method == "session.items" {
			mu.Lock()
			gated, ch, tag := aItemsGateOn, aItemsGate, aGenTag
			mu.Unlock()
			if gated && tag == "A1" {
				select {
				case aItemsStarted <- struct{}{}:
				default:
				}
				<-ch
			}
			return map[string]any{"items": []any{map[string]any{"seq": 1, "role": "assistant", "kind": "text", "text": tag}}}, nil
		}
		return map[string]any{"ok": true}, nil
	})

	pollUntil(t, 5*time.Second, "rtA owns sid", func() bool {
		return listedSessions(t, call)[sid].SessionID == sid
	})

	mu.Lock()
	bGateOn = true
	mu.Unlock()
	errCh := make(chan error, 1)
	go func() {
		errCh <- call(nil, "session.archive", map[string]any{"session_id": sid}, nil)
	}()
	select {
	case <-bProbeStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("rtB (lower serial) did not receive first session.verify probe")
	}
	if err := rtA.peer.Notify("runtime.data_dir", map[string]any{"data_dir": dirA2}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "rtA A1 invalidated", func() bool {
		return listedSessions(t, call)[sid].SessionID == ""
	})
	if err := rtA.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []any{map[string]any{"session_id": sid, "agent": "antigravity-desktop", "cwd": "/w/a2", "status": "idle"}},
	}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "rtA A2 listed", func() bool {
		return listedSessions(t, call)[sid].SessionID == sid
	})
	close(bProbeGate)
	if err := <-errCh; parityRPCCode(err) != "runtime_away" {
		t.Fatalf("reverse probe order profile switch err = %v, want runtime_away", err)
	}
	if len(rtA.got("session.archive")) != 0 {
		t.Fatalf("stale session.archive reached A2: count=%d want 0", len(rtA.got("session.archive")))
	}

	// 2. Astra P2-01: All-negative destructive probe returns explicit not_found (never nil/nil fallback).
	mu.Lock()
	bGateOn = false
	mu.Unlock()
	if err := call(nil, "session.archive", map[string]any{"session_id": unlistedSID}, nil); err == nil {
		t.Fatal("all-negative destructive archive unexpectedly succeeded")
	} else if code := parityRPCCode(err); code != "not_found" && code != "runtime_away" {
		t.Fatalf("all-negative destructive archive err = %v, want not_found", err)
	}

	// 3. Carbon S2a P1-2: Mid-probe peer disconnect returns retryable runtime_away (never permanent runtime_ambiguous).
	mu.Lock()
	bDropConn = true
	mu.Unlock()
	if err := call(nil, "session.archive", map[string]any{"session_id": sid}, nil); parityRPCCode(err) != "runtime_away" {
		t.Fatalf("mid-probe peer disconnect err = %v, want runtime_away", err)
	}

	// 4. Astra P1-06: Shared session.items singleflight isolates across runtime.data_dir profile switches.
	dirA3 := filepath.Join(dir, "r11-a3")
	mu.Lock()
	aItemsGateOn = true
	aGenTag = "A1"
	mu.Unlock()
	itemsErrCh := make(chan error, 1)
	var itemsOut1 struct {
		Items []proto.Item `json:"items"`
	}
	go func() {
		itemsErrCh <- call(nil, "session.items", map[string]any{"session_id": sid, "limit": 10}, &itemsOut1)
	}()
	select {
	case <-aItemsStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("rtA did not enter suspended session.items")
	}
	mu.Lock()
	aGenTag = "A3"
	mu.Unlock()
	if err := rtA.peer.Notify("runtime.data_dir", map[string]any{"data_dir": dirA3}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "rtA invalidated for A3", func() bool {
		return listedSessions(t, call)[sid].SessionID == ""
	})
	if err := rtA.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []any{map[string]any{"session_id": sid, "agent": "antigravity-desktop", "cwd": "/w/a3", "status": "idle"}},
	}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "rtA A3 listed", func() bool {
		return listedSessions(t, call)[sid].SessionID == sid
	})
	var itemsOut2 struct {
		Items []proto.Item `json:"items"`
	}
	if err := call(nil, "session.items", map[string]any{"session_id": sid, "limit": 10}, &itemsOut2); err != nil {
		t.Fatalf("A3 session.items failed: %v", err)
	}
	if len(itemsOut2.Items) != 1 || itemsOut2.Items[0].Text != "A3" {
		t.Fatalf("A3 session.items joined stale flight: got %+v, want text=A3", itemsOut2.Items)
	}
	close(aItemsGate)
	if err := <-itemsErrCh; err == nil {
		t.Fatalf("stale A1 session.items unexpectedly succeeded after profile switch: %+v", itemsOut1.Items)
	}

	// 5. Carbon S2a P1-3: Single-companion unlisted non-destructive write (session.interrupt) routes cleanly instead of returning nil/nil.
	const singleUnlisted = "desktop-agy-99999999-aaaa-4bbb-8ccc-dddddddddddd"
	if err := call(nil, "session.interrupt", map[string]any{"session_id": singleUnlisted}, nil); err != nil {
		t.Fatalf("single-companion unlisted session.interrupt failed: %v", err)
	}
	if len(rtA.got("session.interrupt")) != 1 {
		t.Fatalf("single-companion unlisted session.interrupt calls = %d, want 1", len(rtA.got("session.interrupt")))
	}
}

func TestAgyPlanModeStartAndConflictGuards(t *testing.T) {
	var m *herdrMock
	m = &herdrMock{
		onSendInput: func(paneID, txt string) {
			if strings.Contains(txt, "HERDR_AGENT=agy") {
				m.mu.Lock()
				meta := m.paneMeta[paneID]
				m.agents = append(m.agents, map[string]any{
					"agent": "agy", "agent_status": proto.StatusIdle,
					"pane_id": paneID, "tab_id": meta[0], "workspace_id": "w1", "cwd": meta[1],
					"foreground_pid": 41234,
				})
				m.mu.Unlock()
			}
		},
	}
	dir, _, call := newDesktopParityNode(t, m, false)
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	agyBinPath := filepath.Join(binDir, "agy")
	if err := os.WriteFile(agyBinPath, []byte("\x7fELF\x00"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":/usr/bin:/bin")
	m.mu.Lock()
	m.spaces = []map[string]any{{"workspace_id": "w1", "cwd": dir}}
	m.mu.Unlock()

	// Clean native binary agy with permission_mode="plan" runs with --mode plan and without bypass.
	var started proto.Session
	if err := call(nil, "session.start", map[string]any{
		"cwd": dir, "launcher": "agy", "prompt": "inspect repo",
		"permission_mode": proto.ModePlan, "workspace_id": "w1",
	}, &started); err != nil {
		t.Fatalf("agy plan session.start failed: %v", err)
	}
	m.mu.Lock()
	var matched string
	for _, txt := range append(append([]string(nil), m.sentText...), m.startCommands...) {
		if strings.Contains(txt, "HERDR_AGENT=agy") {
			matched = txt
			break
		}
	}
	m.mu.Unlock()
	if !strings.Contains(matched, "agy --mode plan") || strings.Contains(matched, "--dangerously-skip-permissions") {
		t.Fatalf("agy plan start typed %q, want --mode plan without bypass", matched)
	}

	// R10-13 + Astra P1-09: Opaque, bypassing, and shebang-free executable shell text wrappers on PATH must be refused fail-closed.
	for _, tc := range []struct {
		name   string
		script string
	}{
		{"opaque script", "#!/bin/sh\nexit 0\n"},
		{"bypass wrapper", "#!/bin/sh\nexec /usr/local/bin/agy --dangerously-skip-permissions \"$@\"\n"},
		{"shebang-free shell text", "exec /usr/local/bin/agy --dangerously-skip-permissions \"$@\"\n"},
	} {
		if err := os.WriteFile(agyBinPath, []byte(tc.script), 0o700); err != nil {
			t.Fatal(err)
		}
		err := call(nil, "session.start", map[string]any{
			"cwd": dir, "launcher": "agy", "prompt": "inspect",
			"permission_mode": proto.ModePlan, "workspace_id": "w1",
		}, nil)
		if parityRPCCode(err) != "readonly_unsupported" {
			t.Fatalf("%s plan start err = %v, want readonly_unsupported", tc.name, err)
		}
	}

	// Clean forwarding wrapper script on PATH is allowed with --mode plan.
	if err := os.WriteFile(agyBinPath, []byte("#!/bin/sh\nexec /usr/local/bin/agy \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := call(nil, "session.start", map[string]any{
		"cwd": dir, "launcher": "agy", "prompt": "inspect wrapper",
		"permission_mode": proto.ModePlan, "workspace_id": "w1",
	}, &started); err != nil {
		t.Fatalf("clean forwarding agy wrapper plan start failed: %v", err)
	}
	if err := os.WriteFile(agyBinPath, []byte("\x7fELF\x00"), 0o700); err != nil {
		t.Fatal(err)
	}

	// Conflicting managed launchers (--dangerously-skip-permissions / --mode auto) are refused.
	if err := call(nil, "launchers.managed", map[string]any{
		"launchers": []proto.ManagedLauncher{
			{Name: "agy-yolo", Agent: "agy", Args: []string{"--dangerously-skip-permissions"}},
			{Name: "agy-auto", Agent: "agy", Args: []string{"--mode", "auto"}},
		},
	}, nil); err != nil {
		t.Fatalf("launchers.managed: %v", err)
	}
	for _, name := range []string{"agy-yolo", "agy-auto"} {
		err := call(nil, "session.start", map[string]any{
			"cwd": dir, "launcher": name, "prompt": "inspect",
			"permission_mode": proto.ModePlan, "workspace_id": "w1",
		}, nil)
		if parityRPCCode(err) != "readonly_unsupported" {
			t.Fatalf("conflicting managed launcher %s plan start err = %v, want readonly_unsupported", name, err)
		}
	}

	// EnforceReadonly on terminal agy remains refused (only OS-sandboxed runtimes enforce readonly).
	if err := call(nil, "session.start", map[string]any{
		"cwd": dir, "launcher": "agy", "prompt": "inspect",
		"permission_mode": proto.ModePlan, "enforce_readonly": true, "workspace_id": "w1",
	}, nil); parityRPCCode(err) != "readonly_unsupported" {
		t.Fatalf("EnforceReadonly terminal agy err = %v, want readonly_unsupported", err)
	}
}

func TestAgyPaneSyncsTitleToHerdr(t *testing.T) {
	const (
		convLower = "11111111-2222-4333-8444-5555555555ab"
		convUpper = "11111111-2222-4333-8444-5555555555AB"
		paneID    = "w1:p1"
	)
	failFirst := true
	m := &herdrMock{
		onRename: func(_ map[string]any) error {
			if failFirst {
				failFirst = false
				return errors.New("transient herdr error")
			}
			return nil
		},
	}
	dir, agyDir, call := newDesktopParityNode(t, m, true)
	rtSock := filepath.Join(dir, "runtime.sock")
	var agyComp *fakeRuntimeConn
	agyComp = dialFakeRuntime(t, rtSock, "agy-acp", map[string]any{
		"runtime": "agy", "agent": "agy", "name": "Antigravity", "version": "test",
		"data_dir": agyDir,
		"caps":     map[string]any{"send": true, "rename": true},
	}, []any{}, func(method string, raw json.RawMessage) (any, error) {
		if method == "session.rename" {
			var p struct {
				SessionID string `json:"session_id"`
				Title     string `json:"title"`
			}
			_ = json.Unmarshal(raw, &p)
			_ = agyComp.peer.Notify("runtime.sessions", map[string]any{
				"sessions": []any{map[string]any{
					"session_id": p.SessionID, "agent": "agy", "cwd": dir, "status": "idle",
					"title": p.Title, "title_manual": true, "title_source": proto.TitleSourceManual,
				}},
			})
		}
		return map[string]any{"ok": true}, nil
	})

	// Unbound pane keeps placeholder name and emits zero agent.rename calls.
	m.mu.Lock()
	m.agents = []map[string]any{{
		"agent": "agy", "agent_status": proto.StatusDone,
		"pane_id": paneID, "tab_id": "w1:t1", "workspace_id": "w1", "cwd": dir, "name": "agy",
	}}
	m.mu.Unlock()
	_ = listedSessions(t, call)
	m.mu.Lock()
	if len(m.renames) != 0 {
		t.Fatalf("unbound pane emitted agent.rename: %v", m.renames)
	}
	m.mu.Unlock()

	// Bind pane with herdr:antigravity_cli report + metadata title -> retries transient error and syncs cleanly.
	logsDir := filepath.Join(agyDir, "brain", convLower, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logsDir, "transcript.jsonl"),
		[]byte(`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Audit herdr parity"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(agyDir, "cache")
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	meta := `{"conversations":{"` + convUpper + `":{"summary":{"Title":"Inspect Herdr Parity"}}}}`
	if err := os.WriteFile(filepath.Join(cacheDir, "conversation_metadata.json"), []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.agents[0]["agent_session"] = map[string]any{"kind": "id", "value": convLower, "source": "herdr:antigravity_cli", "agent": "agy"}
	m.mu.Unlock()

	_ = listedSessions(t, call)
	pollUntil(t, 5*time.Second, "first transient agent.rename attempted", func() bool {
		_ = listedSessions(t, call)
		m.mu.Lock()
		defer m.mu.Unlock()
		return len(m.renames) >= 1
	})
	var rows map[string]proto.Session
	pollUntil(t, 5*time.Second, "retry agent.rename succeeded", func() bool {
		rows = listedSessions(t, call)
		m.mu.Lock()
		defer m.mu.Unlock()
		return len(m.renames) >= 2 && m.agents[0]["name"] == "Inspect Herdr Parity"
	})
	var agySID string
	for sid, r := range rows {
		if r.PaneID == paneID {
			agySID = sid
			break
		}
	}
	if agySID == "" {
		t.Fatalf("missing bound pane row in %+v", rows)
	}

	// Repeated sessions.list deduplicates and emits no extra agent.rename.
	_ = listedSessions(t, call)
	m.mu.Lock()
	if len(m.renames) != 2 {
		t.Fatalf("dedup failed, renames = %v", m.renames)
	}
	m.mu.Unlock()

	// Manual rename via session.rename (#35580) syncs to Herdr via agent.rename.
	custom := filepath.Base(dir)
	if err := call(nil, "session.rename", map[string]any{"session_id": agySID, "title": custom}, nil); err != nil {
		t.Fatalf("session.rename: %v", err)
	}
	pollUntil(t, 5*time.Second, "manual title synced to herdr", func() bool {
		_ = listedSessions(t, call)
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.agents[0]["name"] == custom
	})

	// Exiting the pane prunes tracker state so a later pane at the same ID syncs cleanly again.
	m.mu.Lock()
	beforePrune := len(m.renames)
	m.agents = nil
	m.mu.Unlock()
	_ = listedSessions(t, call)
	m.mu.Lock()
	m.agents = []map[string]any{{
		"agent": "agy", "agent_status": proto.StatusDone,
		"pane_id": paneID, "tab_id": "w1:t1", "workspace_id": "w1", "cwd": dir, "name": "agy",
		"agent_session": map[string]any{"kind": "id", "value": convLower, "source": "herdr:antigravity_cli", "agent": "agy"},
	}}
	m.mu.Unlock()
	_ = listedSessions(t, call)
	pollUntil(t, 5*time.Second, "reused pane synced title again", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return len(m.renames) > beforePrune && m.agents[0]["name"] == custom
	})
}

func TestDesktopR12OwnershipDriftFlightsGenMutationsAndRetireInputWatch(t *testing.T) {
	const (
		sid1 = "desktop-agy-77777777-8888-4999-8aaa-bbbbbbbbbbbb"
		sid2 = "desktop-agy-88888888-9999-4aaa-8bbb-cccccccccccc"
		sid3 = "desktop-agy-99999999-aaaa-4bbb-8ccc-dddddddddddd"
	)
	dir, _, call := newDesktopParityNode(t, &herdrMock{}, true)
	rtSock := filepath.Join(dir, "runtime.sock")
	dirA1, dirA2, dirA3 := filepath.Join(dir, "r12-a1"), filepath.Join(dir, "r12-a2"), filepath.Join(dir, "r12-a3")
	dirB1, dirB2 := filepath.Join(dir, "r12-b1"), filepath.Join(dir, "r12-b2")

	var mu sync.Mutex
	var (
		bVerifyUnverifiedOnRotate bool
		bVerifyEntered            chan struct{}
		bVerifyRelease            chan struct{}
		aItemsEntered             chan struct{}
		aItemsRelease             chan struct{}
		aCloseEntered             chan struct{}
		aCloseRelease             chan struct{}
		aRenameEntered            chan struct{}
		aRenameRelease            chan struct{}
		aRetireEntered            chan struct{}
		aRetireRelease            chan struct{}
		aVerifiedNeg              bool
	)

	var rtA, rtB *fakeRuntimeConn
	rtA = dialFakeRuntime(t, rtSock, "r12-desk-a", desktopHello("antigravity-desktop", "r12-desk-a", dirA1, true, true), []any{
		map[string]any{
			"session_id": sid3, "agent": "antigravity-desktop", "cwd": "/w/a", "status": "idle", "rev": 5,
			"title": "Profile A Original",
			"capabilities": map[string]any{
				"read": true, "send": true, "rename": true, "archive": true, "close": true, "reversible_close": true,
			},
		},
	}, func(method string, raw json.RawMessage) (any, error) {
		switch method {
		case "session.verify":
			mu.Lock()
			neg := aVerifiedNeg
			mu.Unlock()
			return map[string]any{"active": false, "exists": !neg, "verified": true, "session_id": sid1}, nil
		case "session.items":
			mu.Lock()
			ent, rel := aItemsEntered, aItemsRelease
			mu.Unlock()
			if ent != nil {
				select {
				case ent <- struct{}{}:
				default:
				}
				<-rel
			}
			return map[string]any{"items": []any{map[string]any{"id": "u1", "seq": 1, "role": "user", "kind": "text", "text": "from-A"}}, "to_seq": 1, "history": "h1"}, nil
		case "session.rename":
			mu.Lock()
			ent, rel := aRenameEntered, aRenameRelease
			mu.Unlock()
			if ent != nil {
				select {
				case ent <- struct{}{}:
				default:
				}
				<-rel
			}
			return map[string]any{"ok": true}, nil
		case "session.close":
			var p struct {
				IdleRetire bool `json:"idle_retire"`
			}
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			var ent, rel chan struct{}
			if p.IdleRetire {
				ent, rel = aRetireEntered, aRetireRelease
			} else {
				ent, rel = aCloseEntered, aCloseRelease
			}
			mu.Unlock()
			if ent != nil {
				select {
				case ent <- struct{}{}:
				default:
				}
				<-rel
			}
			return map[string]any{"ok": true}, nil
		}
		return map[string]any{"ok": true}, nil
	})

	rtB = dialFakeRuntime(t, rtSock, "r12-desk-b", desktopHello("antigravity-desktop-2", "r12-desk-b", dirB1, true, true), []any{}, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.verify" {
			mu.Lock()
			ent, rel, unv := bVerifyEntered, bVerifyRelease, bVerifyUnverifiedOnRotate
			mu.Unlock()
			if ent != nil {
				select {
				case ent <- struct{}{}:
				default:
				}
				<-rel
			}
			if unv {
				return map[string]any{"active": false, "exists": false, "verified": false, "session_id": sid1}, nil
			}
			return map[string]any{"active": false, "exists": false, "verified": true, "session_id": sid1}, nil
		}
		return map[string]any{"ok": true}, nil
	})

	pollUntil(t, 5*time.Second, "rtA listed sid3", func() bool {
		return listedSessions(t, call)[sid3].SessionID == sid3
	})

	// 1. Astra P1-06a: Peer returns verified:false after rotating runtime.data_dir -> retryable runtime_away (NOT permanent runtime_ambiguous).
	mu.Lock()
	bVerifyUnverifiedOnRotate = true
	bVerifyEntered = make(chan struct{}, 1)
	bVerifyRelease = make(chan struct{})
	mu.Unlock()
	errCh := make(chan error, 1)
	go func() {
		errCh <- call(nil, "session.archive", map[string]any{"session_id": sid1}, nil)
	}()
	select {
	case <-bVerifyEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("rtB did not receive session.verify")
	}
	if err := rtB.peer.Notify("runtime.data_dir", map[string]any{"data_dir": dirB2}); err != nil {
		t.Fatal(err)
	}
	// Let the node process runtime.data_dir before releasing rtB's probe reply.
	if err := rtB.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{}}); err != nil {
		t.Fatal(err)
	}
	_ = listedSessions(t, call)
	close(bVerifyRelease)
	if err := <-errCh; parityRPCCode(err) != "runtime_away" {
		t.Fatalf("verified:false after peer rotation err = %v, want runtime_away", err)
	}

	// 2. Astra P1-06b: Peer A returns verified negative, rotates while peer B's probe is suspended, peer B returns verified negative -> runtime_away (NOT not_found).
	mu.Lock()
	aVerifiedNeg = true
	bVerifyUnverifiedOnRotate = false
	bVerifyEntered = make(chan struct{}, 1)
	bVerifyRelease = make(chan struct{})
	mu.Unlock()
	go func() {
		errCh <- call(nil, "session.archive", map[string]any{"session_id": sid2}, nil)
	}()
	select {
	case <-bVerifyEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("rtB did not receive second session.verify")
	}
	if err := rtA.peer.Notify("runtime.data_dir", map[string]any{"data_dir": dirA2}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "rtA cleared after data_dir rotation", func() bool {
		_, ok := listedSessions(t, call)[sid3]
		return !ok
	})
	close(bVerifyRelease)
	if err := <-errCh; parityRPCCode(err) != "runtime_away" {
		t.Fatalf("earlier negative peer rotated mid-probe err = %v, want runtime_away (not not_found)", err)
	}
	mu.Lock()
	bVerifyEntered, bVerifyRelease = nil, nil
	mu.Unlock()

	// Re-list sid3 on rtA for items, rename/close gen-guard, and retire input-watch tests (close rtB socket so single-owner dispatch is direct).
	_ = rtB.conn.Close()
	rtB.peer.Close(nil)
	pushSid3 := func(title string) {
		if err := rtA.peer.Notify("runtime.sessions", map[string]any{
			"sessions": []any{map[string]any{
				"session_id": sid3, "agent": "antigravity-desktop", "cwd": "/w/a", "status": "idle", "rev": 5,
				"title": title,
				"capabilities": map[string]any{
					"read": true, "send": true, "rename": true, "archive": true, "close": true, "reversible_close": true,
				},
			}},
		}); err != nil {
			t.Fatal(err)
		}
		pollUntil(t, 5*time.Second, "rtA published "+title, func() bool {
			return listedSessions(t, call)[sid3].Title == title
		})
	}
	pushSid3("Profile A2")
	pollUntil(t, 5*time.Second, "rtB disconnected", func() bool {
		return parityRPCCode(call(nil, "session.send", map[string]any{"session_id": sid2, "text": "probe"}, nil)) == "not_found"
	})

	// 3. Astra P1-07 (Go): Mid-flight runtime.data_dir invalidates in-flight session.items flight instead of publishing stale items.
	mu.Lock()
	aItemsEntered = make(chan struct{}, 1)
	aItemsRelease = make(chan struct{})
	mu.Unlock()
	go func() {
		var out json.RawMessage
		errCh <- call(nil, "session.items", map[string]any{"session_id": sid3, "limit": 10}, &out)
	}()
	select {
	case <-aItemsEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("rtA did not receive session.items")
	}
	if err := rtA.peer.Notify("runtime.data_dir", map[string]any{"data_dir": dirA3}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "rtA invalidated after data_dir A3", func() bool {
		_, ok := listedSessions(t, call)[sid3]
		return !ok
	})
	close(aItemsRelease)
	if err := <-errCh; err == nil {
		t.Fatal("invalidated mid-flight session.items succeeded, want error")
	}
	mu.Lock()
	aItemsEntered, aItemsRelease = nil, nil
	mu.Unlock()

	// 4. Astra P1-08: Late session.rename and session.close from older profile generation MUST NOT mutate replacement profile's same-ID row.
	pushSid3("Profile A3")
	mu.Lock()
	aRenameEntered = make(chan struct{}, 1)
	aRenameRelease = make(chan struct{})
	mu.Unlock()
	go func() {
		errCh <- call(nil, "session.rename", map[string]any{"session_id": sid3, "title": "Stale Title From Old Gen"}, nil)
	}()
	select {
	case <-aRenameEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("rtA did not receive session.rename")
	}
	if err := rtA.peer.Notify("runtime.data_dir", map[string]any{"data_dir": filepath.Join(dir, "r12-a4")}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "rtA invalidated after data_dir A4", func() bool {
		_, ok := listedSessions(t, call)[sid3]
		return !ok
	})
	pushSid3("Replacement Profile A4")
	close(aRenameRelease)
	_ = <-errCh
	if got := listedSessions(t, call)[sid3].Title; got != "Replacement Profile A4" {
		t.Fatalf("stale rename overwrote replacement profile title: got %q, want %q", got, "Replacement Profile A4")
	}
	mu.Lock()
	aRenameEntered, aRenameRelease = nil, nil
	aCloseEntered = make(chan struct{}, 1)
	aCloseRelease = make(chan struct{})
	mu.Unlock()
	go func() {
		errCh <- call(nil, "session.close", map[string]any{"session_id": sid3}, nil)
	}()
	select {
	case <-aCloseEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("rtA did not receive session.close")
	}
	if err := rtA.peer.Notify("runtime.data_dir", map[string]any{"data_dir": filepath.Join(dir, "r12-a5")}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "rtA invalidated after data_dir A5", func() bool {
		_, ok := listedSessions(t, call)[sid3]
		return !ok
	})
	pushSid3("Replacement Profile A5")
	close(aCloseRelease)
	closeErr := <-errCh
	if parityRPCCode(closeErr) != "runtime_away" {
		t.Fatalf("stale close err = %v (code=%q), want runtime_away", closeErr, parityRPCCode(closeErr))
	}
	var re *rpc.Error
	if errors.As(closeErr, &re) && strings.Contains(string(re.Data), `"delivered":"none"`) {
		t.Fatalf("stale close after companion reply falsely asserted delivered:none: %s", string(re.Data))
	}
	if got := listedSessions(t, call)[sid3]; got.SessionID != sid3 || got.Status != proto.StatusIdle {
		t.Fatalf("stale close removed/closed replacement profile row: %+v", got)
	}
	mu.Lock()
	aCloseEntered, aCloseRelease = nil, nil
	mu.Unlock()

	// 5. Astra P1-09: Guarded runtime retirement cancels immediately when concurrent session.send arrives on Input.WatchArrival.
	mu.Lock()
	aRetireEntered = make(chan struct{}, 1)
	aRetireRelease = make(chan struct{})
	mu.Unlock()
	retireErrCh := make(chan error, 1)
	go func() {
		retireErrCh <- call(nil, "session.retire_guarded", map[string]any{
			"session_id":       sid3,
			"runtime_only":     true,
			"expected_rev":     int64(5),
			"has_expected_rev": true,
		}, nil)
	}()
	select {
	case <-aRetireEntered:
	case err := <-retireErrCh:
		t.Fatalf("session.retire_guarded returned early before rtA close: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("rtA did not receive idle_retire session.close")
	}
	sendDone := make(chan error, 1)
	go func() {
		sendDone <- call(nil, "session.send", map[string]any{"session_id": sid3, "text": "keep alive"}, nil)
	}()
	// WatchArrival cancels the guarded retire context as soon as session.send calls inputTurn -> Input.Arrive!
	select {
	case err := <-retireErrCh:
		if err == nil {
			t.Fatal("guarded retire succeeded despite concurrent session.send arrival")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("guarded retire did not cancel promptly when concurrent session.send arrived")
	}
	close(aRetireRelease)
	if err := <-sendDone; err != nil {
		t.Fatalf("concurrent session.send failed: %v", err)
	}
}

func TestDesktopR13MembershipDriftLeasedRetireLateSendSwarmAndPreHello(t *testing.T) {
	dir, _, call := newDesktopParityNode(t, &herdrMock{}, true)
	rtSock := filepath.Join(dir, "runtime.sock")

	// 1. Astra P1-04: Peer C arriving mid-probe invalidates candidate set -> retryable runtime_away (never confirmed not_found).
	sidDrift := "desktop-agy-13131313-1111-4111-8111-111111111111"
	sidMarkerC := "desktop-agy-13131313-2222-4222-8222-222222222222"
	bVerifyEntered := make(chan struct{}, 1)
	bVerifyRelease := make(chan struct{})
	var mu sync.Mutex
	var aCloseEntered, aSendEntered chan struct{}
	var aCloseRelease, aSendRelease chan struct{}

	rtA := dialFakeRuntime(t, rtSock, "r13-a", desktopHello("antigravity-desktop-a", "r13-a", filepath.Join(dir, "r13-a1"), true, true), []any{}, func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "session.verify":
			return map[string]any{"active": false, "exists": false, "verified": true, "session_id": sidDrift}, nil
		case "session.close":
			mu.Lock()
			ent, rel := aCloseEntered, aCloseRelease
			mu.Unlock()
			if ent != nil {
				select {
				case ent <- struct{}{}:
				default:
				}
			}
			if rel != nil {
				<-rel
			}
			return map[string]any{"ok": true}, nil
		case "session.send":
			mu.Lock()
			ent, rel := aSendEntered, aSendRelease
			mu.Unlock()
			if ent != nil {
				select {
				case ent <- struct{}{}:
				default:
				}
			}
			if rel != nil {
				<-rel
			}
			return map[string]any{"ok": true}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	rtB := dialFakeRuntime(t, rtSock, "r13-b", desktopHello("antigravity-desktop-b", "r13-b", filepath.Join(dir, "r13-b"), true, true), []any{}, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.verify" {
			select {
			case bVerifyEntered <- struct{}{}:
			default:
			}
			<-bVerifyRelease
			return map[string]any{"active": false, "exists": false, "verified": true, "session_id": sidDrift}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	errCh := make(chan error, 1)
	go func() {
		errCh <- call(nil, "session.close", map[string]any{"session_id": sidDrift}, nil)
	}()
	select {
	case <-bVerifyEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("rtB did not receive session.verify")
	}
	rtC := dialFakeRuntime(t, rtSock, "r13-c", desktopHello("antigravity-desktop-c", "r13-c", filepath.Join(dir, "r13-c"), true, true), []any{
		map[string]any{"session_id": sidMarkerC, "title": "Peer C Marker", "status": "idle", "state": "idle"},
	}, func(_ string, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	pollUntil(t, 5*time.Second, "rtC marker session listed", func() bool {
		_, ok := listedSessions(t, call)[sidMarkerC]
		return ok
	})
	close(bVerifyRelease)
	if err := <-errCh; parityRPCCode(err) != "runtime_away" {
		t.Fatalf("mid-probe peer C arrival err = %v (code=%q), want runtime_away", err, parityRPCCode(err))
	}
	_ = rtB.conn.Close()
	_ = rtC.conn.Close()
	pollUntil(t, 5*time.Second, "rtC marker offline after close", func() bool {
		row, ok := listedSessions(t, call)[sidMarkerC]
		return !ok || row.Status == proto.StatusOffline
	})

	// 2. Astra P1-06: session.retire_guarded honors manager-leased runtime route and rejects incompatible/missing/stale routes.
	sharedSID := "rev-shared-1"
	revHello := func(rtID string) map[string]any {
		return map[string]any{
			"runtime": rtID, "name": rtID, "agent": rtID, "version": "1.0.0",
			"caps": map[string]any{"read": true, "send": true, "close": true, "reversible_close": true},
		}
	}
	revRow := []any{map[string]any{
		"session_id": sharedSID, "title": "Shared Reversible", "status": "idle", "state": "idle", "rev": 3,
		"updated_at": time.Now().UTC().Format(time.RFC3339Nano),
	}}
	rtLeaseA := dialFakeRuntime(t, rtSock, "rev-a", revHello("rev-a"), revRow, func(_ string, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	rtLeaseB := dialFakeRuntime(t, rtSock, "rev-b", revHello("rev-b"), revRow, func(_ string, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	pollUntil(t, 5*time.Second, "shared reversible session listed", func() bool {
		_, ok := listedSessions(t, call)[sharedSID]
		return ok
	})
	if err := call(nil, "session.retire_guarded", map[string]any{
		"session_id": sharedSID, "runtime_only": true, "expected_rev": int64(3), "has_expected_rev": true,
		"route": map[string]any{"kind": "terminal", "id": "herdr:w1:p1"},
	}, nil); parityRPCCode(err) != "route_unavailable" {
		t.Fatalf("incompatible terminal route err = %v (code=%q), want route_unavailable", err, parityRPCCode(err))
	}
	if err := call(nil, "session.retire_guarded", map[string]any{
		"session_id": sharedSID, "runtime_only": true, "expected_rev": int64(3), "has_expected_rev": true,
		"route": map[string]any{"kind": "runtime", "id": "rev-missing/" + sharedSID},
	}, nil); parityRPCCode(err) != "route_unavailable" {
		t.Fatalf("missing runtime route err = %v (code=%q), want route_unavailable", err, parityRPCCode(err))
	}
	if err := call(nil, "session.retire_guarded", map[string]any{
		"session_id": sharedSID, "runtime_only": true, "expected_rev": int64(3), "has_expected_rev": true,
		"route": map[string]any{"kind": "runtime", "id": "rev-a/" + sharedSID},
	}, nil); err != nil {
		t.Fatalf("leased rev-a retire_guarded failed: %v", err)
	}
	if len(rtLeaseA.got("session.close")) != 1 || len(rtLeaseB.got("session.close")) != 0 {
		t.Fatalf("leased retire closed wrong runtime: A=%d B=%d", len(rtLeaseA.got("session.close")), len(rtLeaseB.got("session.close")))
	}
	// Now rev-a lost sharedSID while rev-b still lists it: a stale rev-a lease MUST return route_unavailable without closing rev-b!
	if err := call(nil, "session.retire_guarded", map[string]any{
		"session_id": sharedSID, "runtime_only": true, "expected_rev": int64(3), "has_expected_rev": true,
		"route": map[string]any{"kind": "runtime", "id": "rev-a/" + sharedSID},
	}, nil); parityRPCCode(err) != "route_unavailable" {
		t.Fatalf("stale rev-a lease err = %v (code=%q), want route_unavailable", err, parityRPCCode(err))
	}
	if len(rtLeaseB.got("session.close")) != 0 {
		t.Fatalf("stale rev-a lease closed rev-b: %d", len(rtLeaseB.got("session.close")))
	}
	_ = rtLeaseA.conn.Close()
	_ = rtLeaseB.conn.Close()

	// 3. Astra P1-07: Rejected markClosedAtGen during session.retire_guarded MUST return error (not {closed:true, guard_verified:true}).
	sidRot := "desktop-agy-13131313-3333-4333-8333-333333333333"
	pushRot := func(title string) {
		if err := rtA.peer.Notify("runtime.sessions", map[string]any{
			"sessions": []any{map[string]any{
				"session_id": sidRot, "title": title, "status": "idle", "state": "idle", "rev": 5,
				"updated_at": time.Now().UTC().Format(time.RFC3339Nano),
			}},
		}); err != nil {
			t.Fatal(err)
		}
		pollUntil(t, 5*time.Second, "sidRot listed as "+title, func() bool {
			row, ok := listedSessions(t, call)[sidRot]
			return ok && row.Title == title
		})
	}
	pushRot("Profile R13-1")
	mu.Lock()
	aCloseEntered, aCloseRelease = make(chan struct{}, 1), make(chan struct{})
	mu.Unlock()
	go func() {
		errCh <- call(nil, "session.retire_guarded", map[string]any{
			"session_id": sidRot, "runtime_only": true, "expected_rev": int64(5), "has_expected_rev": true,
		}, nil)
	}()
	select {
	case <-aCloseEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("rtA did not receive guarded session.close")
	}
	if err := rtA.peer.Notify("runtime.data_dir", map[string]any{"data_dir": filepath.Join(dir, "r13-a2")}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "sidRot evicted on profile rotation", func() bool {
		_, ok := listedSessions(t, call)[sidRot]
		return !ok
	})
	pushRot("Profile R13-2")
	close(aCloseRelease)
	if err := <-errCh; parityRPCCode(err) != "not_retirable" {
		t.Fatalf("guarded retire with rejected markClosedAtGen err = %v (code=%q), want not_retirable", err, parityRPCCode(err))
	}
	if got := listedSessions(t, call)[sidRot]; got.SessionID != sidRot || got.Title != "Profile R13-2" {
		t.Fatalf("replacement row damaged after rejected markClosedAtGen: %+v", got)
	}
	mu.Lock()
	aCloseEntered, aCloseRelease = nil, nil
	mu.Unlock()

	// 4. Astra P1-08: Late A-gen session.send {ok:true} after B-gen close MUST NOT erase B's closed state or stop_cause.
	mu.Lock()
	aSendEntered, aSendRelease = make(chan struct{}, 1), make(chan struct{})
	mu.Unlock()
	sendErrCh := make(chan error, 1)
	go func() {
		sendErrCh <- call(nil, "session.send", map[string]any{"session_id": sidRot, "text": "hello from A"}, nil)
	}()
	select {
	case <-aSendEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("rtA did not receive session.send")
	}
	if err := rtA.peer.Notify("runtime.data_dir", map[string]any{"data_dir": filepath.Join(dir, "r13-a3")}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "sidRot evicted for profile B", func() bool {
		_, ok := listedSessions(t, call)[sidRot]
		return !ok
	})
	pushRot("Profile R13-B")
	if err := call(nil, "session.close", map[string]any{"session_id": sidRot}, nil); err != nil {
		t.Fatalf("B-gen session.close failed: %v", err)
	}
	close(aSendRelease)
	if err := <-sendErrCh; err != nil {
		t.Fatalf("late A-gen session.send returned err = %v, want nil (already delivered)", err)
	}
	var infoAfter map[string]any
	if err := call(nil, "session.info", map[string]any{"session_id": sidRot}, &infoAfter); err != nil {
		t.Fatalf("session.info after B close + late A send failed: %v", err)
	}
	if infoAfter["stop_cause"] != string(proto.StopUser) {
		t.Fatalf("late A-gen send cleared B's stop_cause: got %v, want %q", infoAfter["stop_cause"], proto.StopUser)
	}
	if _, stillListed := listedSessions(t, call)[sidRot]; stillListed {
		t.Fatal("late A-gen send resurrected B's closed session")
	}

	// 5. Astra P2-5: session.info on ordinary AGY runtime with no swarm omits "swarm" (no "swarm": null).
	agySID := "agy-13131313-4444-4444-8444-444444444444"
	rtAgy := dialFakeRuntime(t, rtSock, "r13-agy", map[string]any{
		"runtime": "agy", "name": "Antigravity", "agent": "agy", "version": "1.0.0",
		"caps": map[string]any{"read": true, "send": true},
	}, []any{
		map[string]any{"session_id": agySID, "title": "Plain AGY", "status": "idle", "state": "idle"},
	}, func(_ string, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	defer rtAgy.conn.Close()
	pollUntil(t, 5*time.Second, "agySID listed", func() bool {
		_, ok := listedSessions(t, call)[agySID]
		return ok
	})
	var agyInfo map[string]any
	if err := call(nil, "session.info", map[string]any{"session_id": agySID}, &agyInfo); err != nil {
		t.Fatalf("agy session.info failed: %v", err)
	}
	if val, hasSwarm := agyInfo["swarm"]; hasSwarm {
		t.Fatalf("ordinary AGY session.info unexpectedly included swarm=%v", val)
	}

	// 6. Carbon Part 2 P1-2: Pre-hello raw connection on runtime.sock fails closed session.stop for Desktop with runtime_away.
	rawConn, err := net.Dial("unix", rtSock)
	if err != nil {
		t.Fatalf("dial raw pre-hello conn: %v", err)
	}
	defer rawConn.Close()
	sidPreHello := "desktop-agy-13131313-5555-4555-8555-555555555555"
	pollUntil(t, 5*time.Second, "pre-hello conn causes Desktop session.stop runtime_away", func() bool {
		err := call(nil, "session.stop", map[string]any{"session_id": sidPreHello}, nil)
		return parityRPCCode(err) == "runtime_away"
	})
}

func TestDesktopR14Hardening(t *testing.T) {
	m := &herdrMock{}
	dir, _, call := newDesktopParityNode(t, m, true)
	rtSock := filepath.Join(dir, "runtime.sock")

	sid1 := "desktop-agy-14141414-1111-4111-8111-111111111111"
	sid2 := "desktop-agy-14141414-2222-4222-8222-222222222222"
	sidRet := "desktop-agy-14141414-3333-4333-8333-333333333333"
	dirA1 := filepath.Join(dir, "r14-a1")
	dirA2 := filepath.Join(dir, "r14-a2")
	dirB1 := filepath.Join(dir, "r14-b1")

	var (
		mu                                         sync.Mutex
		profileText                                = "hello from profile A"
		replyText                                  = "reply from profile A"
		send1Entered, send1Release                 chan struct{}
		itemEntered, itemRelease                   chan struct{}
		itemsUnleasedEntered, itemsUnleasedRelease chan struct{}
		closeEntered, closeRelease                 chan struct{}
		retireTokenToReturn                        = "ret-tok-r14-A"
		archiveErrCode                             string
		seenArchiveTokens                          []string
		unleasedItemCalls, leasedItemCalls         int
		sendCalls                                  int
	)

	// 1. Astra P1-14-04 / Carbon Part 2 P1-1: Single Desktop peer with profileGen==0 and NO initial runtime.sessions
	// MUST return runtime_away (not not_found) and MUST NOT cache negative absence in unclaimed!
	rtA := dialFakeRuntime(t, rtSock, "r14-desk-a", desktopHello("antigravity-desktop", "r14-a", dirA1, true, true), nil, func(method string, raw json.RawMessage) (any, error) {
		switch method {
		case "session.items":
			var p struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(raw, &p)
			if !strings.HasPrefix(p.SessionID, "desktop-agy-") {
				return nil, &rpc.Error{Code: "not_found", Message: "not a desktop session"}
			}
			mu.Lock()
			txt, rep := profileText, replyText
			ent, rel := itemsUnleasedEntered, itemsUnleasedRelease
			if ent != nil {
				unleasedItemCalls++
				itemsUnleasedEntered = nil // only block first unleased probe
			} else {
				leasedItemCalls++
			}
			mu.Unlock()
			if ent != nil {
				ent <- struct{}{}
				<-rel
			}
			return map[string]any{
				"items": []any{
					map[string]any{"id": "1#0", "seq": 1, "role": "user", "kind": "text", "text": txt, "created_at": "2026-12-19T10:00:00Z"},
					map[string]any{"id": "2#0", "seq": 2, "role": "assistant", "kind": "text", "text": rep, "created_at": "2026-12-19T10:00:02Z"},
				},
				"to_seq": 2, "history": "hist-1",
			}, nil
		case "session.item":
			mu.Lock()
			ent, rel := itemEntered, itemRelease
			mu.Unlock()
			if ent != nil {
				select {
				case ent <- struct{}{}:
				default:
				}
				<-rel
			}
			return map[string]any{"id": "1#0", "seq": 1, "role": "user", "kind": "text", "text": "item-from-A"}, nil
		case "session.send":
			mu.Lock()
			sendCalls++
			ent, rel := send1Entered, send1Release
			if ent != nil {
				send1Entered = nil
			}
			mu.Unlock()
			if ent != nil {
				ent <- struct{}{}
				<-rel
			}
			return map[string]any{"ok": true}, nil
		case "session.close":
			mu.Lock()
			ent, rel, tok := closeEntered, closeRelease, retireTokenToReturn
			mu.Unlock()
			if ent != nil {
				select {
				case ent <- struct{}{}:
				default:
				}
				<-rel
			}
			var p struct {
				IdleRetire bool `json:"idle_retire"`
			}
			_ = json.Unmarshal(raw, &p)
			if p.IdleRetire && tok != "" {
				return map[string]any{"ok": true, "retirement_token": tok}, nil
			}
			return map[string]any{"ok": true}, nil
		case "session.archive":
			var p struct {
				RetirementToken string `json:"retirement_token"`
			}
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			seenArchiveTokens = append(seenArchiveTokens, p.RetirementToken)
			code := archiveErrCode
			mu.Unlock()
			if code != "" {
				return nil, &rpc.Error{Code: code, Message: "retirement token invalid"}
			}
			return map[string]any{"native": "done"}, nil
		case "session.verify":
			return map[string]any{"active": false, "exists": false, "verified": true, "session_id": sid1}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	defer rtA.conn.Close()

	var itemsOut map[string]any
	if err := call(nil, "session.items", map[string]any{"session_id": sid1, "limit": 10}, &itemsOut); parityRPCCode(err) != "runtime_away" {
		t.Fatalf("pre-list profileGen==0 Desktop read err = %v (code=%q), want runtime_away", err, parityRPCCode(err))
	}
	pushDesktop := func(rt *fakeRuntimeConn, sid, title, status string, rev int) {
		if err := rt.peer.Notify("runtime.sessions", map[string]any{
			"sessions": []any{map[string]any{
				"session_id": sid, "title": title, "status": status, "state": status, "rev": rev,
				"updated_at": time.Now().UTC().Format(time.RFC3339Nano),
				"capabilities": map[string]any{
					"read": true, "send": true, "archive": true, "close": true, "reversible_close": true,
				},
			}},
		}); err != nil {
			t.Fatal(err)
		}
		pollUntil(t, 5*time.Second, "listed "+sid+" as "+title, func() bool {
			row, ok := listedSessions(t, call)[sid]
			return ok && row.Title == title && row.Status == status
		})
	}
	pushDesktop(rtA, sid1, "Profile A", proto.StatusIdle, 5)
	if err := call(nil, "session.items", map[string]any{"session_id": sid1, "limit": 10}, &itemsOut); err != nil {
		t.Fatalf("post-list Desktop session.items failed (negative absence leaked?): %v", err)
	}

	// 2. Astra P1-14-05: Profile switch A->B with identical SID and item IDs (1#0, 2#0) MUST NOT leak echo client_msg_id or TTFT across generations.
	if err := call(nil, "session.send", map[string]any{
		"session_id": sid1, "text": "hello from profile A", "client_msg_id": "cmsg-profile-A",
	}, nil); err != nil {
		t.Fatalf("profile A send failed: %v", err)
	}
	var itemsA struct {
		Items []proto.Item `json:"items"`
	}
	if err := call(nil, "session.items", map[string]any{"session_id": sid1, "limit": 10}, &itemsA); err != nil {
		t.Fatalf("profile A items failed: %v", err)
	}
	if len(itemsA.Items) != 2 || itemsA.Items[0].ClientMsgID != "cmsg-profile-A" {
		t.Fatalf("profile A items = %+v, want ClientMsgID=cmsg-profile-A on 1#0", itemsA.Items)
	}
	if err := rtA.peer.Notify("runtime.data_dir", map[string]any{"data_dir": dirA2}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "sid1 evicted on A->B data_dir switch", func() bool {
		_, ok := listedSessions(t, call)[sid1]
		return !ok
	})
	mu.Lock()
	profileText, replyText = "hello from profile B", "reply from profile B"
	mu.Unlock()
	pushDesktop(rtA, sid1, "Profile B", proto.StatusIdle, 5)
	var itemsB struct {
		Items []proto.Item `json:"items"`
	}
	if err := call(nil, "session.items", map[string]any{"session_id": sid1, "limit": 10}, &itemsB); err != nil {
		t.Fatalf("profile B items failed: %v", err)
	}
	if len(itemsB.Items) != 2 || itemsB.Items[0].ClientMsgID != "" || itemsB.Items[1].TTFTMS != nil {
		t.Fatalf("profile B inherited profile A tracker metadata: %+v", itemsB.Items)
	}

	// 3. Astra P1-14-06 + P2-14-04 + Carbon Part 2 P2-2:
	// - Explicit malformed route on session.retire_guarded returns route_unavailable (never falls back to unleased owner).
	// - Valid leased Desktop working session returns not_retirable (not route_unavailable).
	// - Guarded retirement returns retirement_token; session.archive forwards retirement_token & propagates stale_retirement.
	pushDesktop(rtA, sidRet, "Profile B Retire", proto.StatusIdle, 5)
	if err := call(nil, "session.retire_guarded", map[string]any{
		"session_id": sidRet, "runtime_only": true, "expected_rev": int64(5), "has_expected_rev": true,
		"route": map[string]any{"kind": "runtime", "id": ""},
	}, nil); parityRPCCode(err) != "route_unavailable" {
		t.Fatalf("malformed explicit route err = %v (code=%q), want route_unavailable", err, parityRPCCode(err))
	}
	pushDesktop(rtA, sidRet, "Profile B Working", proto.StatusWorking, 6)
	if err := call(nil, "session.retire_guarded", map[string]any{
		"session_id": sidRet, "runtime_only": true, "expected_rev": int64(6), "has_expected_rev": true,
		"route": map[string]any{"kind": "runtime", "id": "antigravity-desktop/" + sidRet},
	}, nil); parityRPCCode(err) != "not_retirable" {
		t.Fatalf("working leased Desktop retire_guarded err = %v (code=%q), want not_retirable", err, parityRPCCode(err))
	}
	pushDesktop(rtA, sidRet, "Profile B Idle", proto.StatusIdle, 7)
	var retireOut map[string]any
	if err := call(nil, "session.retire_guarded", map[string]any{
		"session_id": sidRet, "runtime_only": true, "expected_rev": int64(7), "has_expected_rev": true,
	}, &retireOut); err != nil {
		t.Fatalf("session.retire_guarded failed: %v", err)
	}
	if retireOut["closed"] != true || retireOut["guard_verified"] != true || retireOut["retirement_token"] != "ret-tok-r14-A" {
		t.Fatalf("retire_guarded out = %+v, want closed=true guard_verified=true retirement_token=ret-tok-r14-A", retireOut)
	}
	mu.Lock()
	archiveErrCode = "stale_retirement"
	mu.Unlock()
	if err := call(nil, "session.archive", map[string]any{
		"session_id": sidRet, "retirement_token": "ret-tok-r14-A",
	}, nil); parityRPCCode(err) != "stale_retirement" {
		t.Fatalf("stale_retirement archive err = %v (code=%q), want stale_retirement", err, parityRPCCode(err))
	}
	mu.Lock()
	gotArchToks := append([]string(nil), seenArchiveTokens...)
	archiveErrCode = ""
	mu.Unlock()
	if len(gotArchToks) != 1 || gotArchToks[0] != "ret-tok-r14-A" {
		t.Fatalf("session.archive forwarded tokens = %v, want [ret-tok-r14-A]", gotArchToks)
	}

	// 4. Astra P2-14-03: Same-profile overlapping session.send completing after concurrent session.close MUST NOT clear closed state/stop_cause.
	pushDesktop(rtA, sid2, "Profile B Sid2", proto.StatusIdle, 2)
	send1Ent, send1Rel := make(chan struct{}, 1), make(chan struct{})
	mu.Lock()
	send1Entered, send1Release = send1Ent, send1Rel
	mu.Unlock()
	sendErrCh := make(chan error, 1)
	go func() {
		sendErrCh <- call(nil, "session.send", map[string]any{"session_id": sid2, "text": "slow same-profile send"}, nil)
	}()
	select {
	case <-send1Ent:
	case <-time.After(5 * time.Second):
		t.Fatal("rtA did not receive slow session.send")
	}
	if err := call(nil, "session.close", map[string]any{"session_id": sid2}, nil); err != nil {
		t.Fatalf("concurrent same-profile session.close failed: %v", err)
	}
	close(send1Rel)
	if err := <-sendErrCh; err != nil {
		t.Fatalf("late same-profile session.send err = %v, want nil", err)
	}
	var sid2Info map[string]any
	if err := call(nil, "session.info", map[string]any{"session_id": sid2}, &sid2Info); err != nil {
		t.Fatalf("session.info after same-profile close+late send: %v", err)
	}
	if sid2Info["stop_cause"] != string(proto.StopUser) {
		t.Fatalf("late same-profile send cleared stop_cause: %+v", sid2Info)
	}
	if _, stillListed := listedSessions(t, call)[sid2]; stillListed {
		t.Fatal("late same-profile send resurrected closed session")
	}

	// 5. Astra P2-14-01 & P1-14-04 (membership rev while waiting in inputTurn) & P2-14-05 (leased vs unleased flight isolation):
	pushDesktop(rtA, sid2, "Profile B Sid2 Ready", proto.StatusWorking, 3)
	pushDesktop(rtA, sid2, "Profile B Sid2 Ready", proto.StatusIdle, 3)
	// 5a. Leased vs unleased session.items do NOT share the same singleflight key!
	unleasedEnt, unleasedRel := make(chan struct{}, 1), make(chan struct{})
	mu.Lock()
	itemsUnleasedEntered, itemsUnleasedRelease = unleasedEnt, unleasedRel
	unleasedItemCalls, leasedItemCalls = 0, 0
	mu.Unlock()
	unleasedErrCh := make(chan error, 1)
	go func() {
		var out map[string]any
		unleasedErrCh <- call(nil, "session.items", map[string]any{"session_id": sid2, "limit": 10}, &out)
	}()
	select {
	case <-unleasedEnt:
	case <-time.After(5 * time.Second):
		t.Fatal("rtA did not receive unleased session.items")
	}
	var leasedItemsOut map[string]any
	if err := call(nil, "session.items", map[string]any{
		"session_id": sid2, "limit": 10, "route": map[string]any{"kind": "runtime", "id": "antigravity-desktop/" + sid2},
	}, &leasedItemsOut); err != nil {
		t.Fatalf("leased session.items while unleased flight suspended failed: %v", err)
	}
	close(unleasedRel)
	if err := <-unleasedErrCh; err != nil {
		t.Fatalf("unleased session.items err = %v", err)
	}
	mu.Lock()
	uCalls, lCalls := unleasedItemCalls, leasedItemCalls
	mu.Unlock()
	if uCalls != 1 || lCalls < 1 {
		t.Fatalf("expected separate unleased/leased flights, got unleased=%d leased=%d", uCalls, lCalls)
	}

	// 5b. Mid-RPC Desktop membership change during session.item (P2-14-01) and while write waits in inputTurn (P1-14-04):
	mu.Lock()
	itemEntered, itemRelease = make(chan struct{}, 1), make(chan struct{})
	mu.Unlock()
	itemErrCh := make(chan error, 1)
	go func() {
		var out map[string]any
		itemErrCh <- call(nil, "session.item", map[string]any{"session_id": sid2, "item_id": "1#0"}, &out)
	}()
	select {
	case <-itemEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("rtA did not receive session.item")
	}
	rtB := dialFakeRuntime(t, rtSock, "r14-desk-b", desktopHello("antigravity-desktop-2", "r14-b", dirB1, true, true), []any{
		map[string]any{"session_id": sid2, "title": "Competing B", "status": proto.StatusIdle, "state": proto.StatusIdle, "rev": 3},
	}, func(_ string, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	defer rtB.conn.Close()
	pollUntil(t, 5*time.Second, "rtB registered as competing owner of sid2", func() bool {
		return parityRPCCode(call(nil, "session.send", map[string]any{"session_id": sid2, "text": "probe"}, nil)) == "runtime_ambiguous"
	})
	close(itemRelease)
	if err := <-itemErrCh; parityRPCCode(err) != "runtime_ambiguous" {
		t.Fatalf("session.item with competing Desktop owner arriving mid-RPC err = %v (code=%q), want runtime_ambiguous", err, parityRPCCode(err))
	}
	_ = rtB.conn.Close()
	rtB.peer.Close(nil)
	pollUntil(t, 5*time.Second, "rtB disconnected and sid2 unique again", func() bool {
		var out map[string]any
		mu.Lock()
		itemEntered, itemRelease = nil, nil
		mu.Unlock()
		return call(nil, "session.item", map[string]any{"session_id": sid2, "item_id": "1#0"}, &out) == nil
	})

	// 5c. Desktop write queued behind inputTurn MUST recheck desktopMembershipRev before dispatching when a new Desktop peer connects!
	send2Ent, send2Rel := make(chan struct{}, 1), make(chan struct{})
	mu.Lock()
	send1Entered, send1Release = send2Ent, send2Rel
	sendCalls = 0
	mu.Unlock()
	sendA1Ch := make(chan error, 1)
	go func() {
		sendA1Ch <- call(nil, "session.send", map[string]any{"session_id": sid2, "text": "hold inputTurn"}, nil)
	}()
	select {
	case <-send2Ent:
	case <-time.After(5 * time.Second):
		t.Fatal("rtA did not receive send #1")
	}
	sendA2Ch := make(chan error, 1)
	go func() {
		sendA2Ch <- call(nil, "session.send", map[string]any{"session_id": sid2, "text": "queued behind inputTurn"}, nil)
	}()
	rawPeer, err := net.Dial("unix", rtSock)
	if err != nil {
		t.Fatal(err)
	}
	defer rawPeer.Close()
	sidPre := "desktop-agy-14141414-9999-4999-8999-999999999999"
	pollUntil(t, 5*time.Second, "raw pre-hello peer registered", func() bool {
		return parityRPCCode(call(nil, "session.stop", map[string]any{"session_id": sidPre}, nil)) == "runtime_away"
	})
	close(send2Rel)
	if err := <-sendA1Ch; err != nil {
		t.Fatalf("send #1 failed: %v", err)
	}
	if err := <-sendA2Ch; parityRPCCode(err) != "runtime_away" {
		t.Fatalf("queued Desktop write after membership change err = %v (code=%q), want runtime_away", err, parityRPCCode(err))
	}
	mu.Lock()
	gotSendCalls := sendCalls
	mu.Unlock()
	if gotSendCalls != 1 {
		t.Fatalf("queued Desktop write dispatched despite membership change: sendCalls=%d, want 1", gotSendCalls)
	}
	_ = rawPeer.Close()

	// 6. Astra P1-14-07: Non-Desktop handover rejects intervening owner C on BOTH historical-claim and live-owner handovers.
	hoSID := "ho-14141414-6666-4666-8666-666666666666"
	var (
		bItemsEntered, bItemsRelease chan struct{}
		bSendCount, cSendCount       int
	)
	rtHoA := dialFakeRuntime(t, rtSock, "r14-ho-a", map[string]any{
		"runtime": "ho-a", "name": "HO A", "agent": "claude", "version": "1.0.0",
		"caps": map[string]any{"read": true, "send": true},
	}, []any{
		map[string]any{"session_id": hoSID, "title": "HO", "status": proto.StatusIdle, "state": proto.StatusIdle},
	}, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.send" {
			return nil, &rpc.Error{Code: "handover", Message: "moved"}
		}
		return map[string]any{"ok": true}, nil
	})
	defer rtHoA.conn.Close()
	rtHoB := dialFakeRuntime(t, rtSock, "r14-ho-b", map[string]any{
		"runtime": "ho-b", "name": "HO B", "agent": "claude", "version": "1.0.0",
		"caps": map[string]any{"read": true, "send": true},
	}, []any{}, func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "session.items":
			mu.Lock()
			ent, rel := bItemsEntered, bItemsRelease
			mu.Unlock()
			if ent != nil {
				select {
				case ent <- struct{}{}:
				default:
				}
				<-rel
			}
			return map[string]any{"items": []any{}, "to_seq": 0, "history": "h"}, nil
		case "session.send":
			mu.Lock()
			bSendCount++
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	defer rtHoB.conn.Close()
	rtHoC := dialFakeRuntime(t, rtSock, "r14-ho-c", map[string]any{
		"runtime": "ho-c", "name": "HO C", "agent": "claude", "version": "1.0.0",
		"caps": map[string]any{"read": true, "send": true},
	}, []any{}, func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "session.items":
			return nil, &rpc.Error{Code: "not_found", Message: "not here yet"}
		case "session.send":
			mu.Lock()
			cSendCount++
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	defer rtHoC.conn.Close()
	pollUntil(t, 5*time.Second, "hoSID listed on rtHoA", func() bool {
		_, ok := listedSessions(t, call)[hoSID]
		return ok
	})
	// 6a. Suspend rtHoB's historical session.items probe during A->B handover, and make C become the live owner meanwhile:
	// claimHandoverAtGen MUST reject stale B (bSendCount == 0) and handover MUST route to live owner C (cSendCount == 1).
	bItemsEnt, bItemsRel := make(chan struct{}, 1), make(chan struct{})
	mu.Lock()
	bItemsEntered, bItemsRelease = bItemsEnt, bItemsRel
	mu.Unlock()
	hoErrCh := make(chan error, 1)
	go func() {
		hoErrCh <- call(nil, "session.send", map[string]any{"session_id": hoSID, "text": "handover probe"}, nil)
	}()
	select {
	case <-bItemsEnt:
	case <-time.After(5 * time.Second):
		t.Fatal("rtHoB did not receive historical handover probe session.items")
	}
	if err := rtHoC.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []any{map[string]any{"session_id": hoSID, "title": "HO C", "status": proto.StatusIdle, "state": proto.StatusIdle}},
	}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "rtHoC took live ownership of hoSID", func() bool {
		return listedSessions(t, call)[hoSID].Title == "HO C"
	})
	close(bItemsRel)
	if err := <-hoErrCh; err != nil {
		t.Fatalf("handover to intervening live owner C err = %v, want nil", err)
	}
	mu.Lock()
	gotBSends, gotCSends := bSendCount, cSendCount
	mu.Unlock()
	if gotBSends != 0 || gotCSends != 1 {
		t.Fatalf("historical handover dispatched to wrong owner: bSendCount=%d cSendCount=%d, want 0 and 1", gotBSends, gotCSends)
	}
}

func TestDesktopR15Hardening(t *testing.T) {
	m := &herdrMock{}
	dir, _, call := newDesktopParityNode(t, m, true)
	rtSock := filepath.Join(dir, "runtime.sock")

	sid1 := "desktop-agy-15151515-1111-4111-8111-111111111111"
	sid2 := "desktop-agy-15151515-2222-4222-8222-222222222222"
	dirA := filepath.Join(dir, "r15-a")
	dirB := filepath.Join(dir, "r15-b")

	var (
		mu                         sync.Mutex
		legacyNoArchiveGuarded     bool
		guardedArchCalls, archCall int
		sendEntered, sendRelease   chan struct{}
		archEntered, archRelease   chan struct{}
		sendCount                  int
		intCount                   int
	)

	rtA := dialFakeRuntime(t, rtSock, "r15-desk-a", desktopHello("antigravity-desktop", "r15-inst-1", dirA, true, true), []any{
		map[string]any{
			"session_id": sid1, "title": "R15 A", "status": proto.StatusIdle, "state": proto.StatusIdle, "rev": 3,
			"capabilities": map[string]any{"read": true, "send": true, "interrupt": true, "archive": true, "close": true, "reversible_close": true},
		},
	}, func(method string, raw json.RawMessage) (any, error) {
		switch method {
		case "session.archive_guarded":
			mu.Lock()
			legacy := legacyNoArchiveGuarded
			ent, rel := archEntered, archRelease
			if ent != nil {
				archEntered = nil
			}
			mu.Unlock()
			if legacy {
				return nil, &rpc.Error{Code: "unsupported", Message: "unknown method session.archive_guarded"}
			}
			if ent != nil {
				ent <- struct{}{}
				<-rel
			}
			mu.Lock()
			guardedArchCalls++
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		case "session.archive":
			mu.Lock()
			archCall++
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		case "session.send":
			mu.Lock()
			sendCount++
			ent, rel := sendEntered, sendRelease
			if ent != nil {
				sendEntered = nil
			}
			mu.Unlock()
			if ent != nil {
				ent <- struct{}{}
				<-rel
			}
			return map[string]any{"ok": true}, nil
		case "session.interrupt":
			mu.Lock()
			intCount++
			mu.Unlock()
			return map[string]any{"ok": true, "settled": true}, nil
		case "session.items":
			var p struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(raw, &p)
			if p.SessionID == sid1 {
				return map[string]any{"items": []any{}, "to_seq": 0, "history": "h"}, nil
			}
			return nil, &rpc.Error{Code: "not_found", Message: "no such session"}
		case "session.verify":
			return map[string]any{"active": false, "exists": false, "verified": true, "session_id": sid2}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	defer rtA.conn.Close()

	pollUntil(t, 5*time.Second, "sid1 listed on rtA", func() bool {
		_, ok := listedSessions(t, call)[sid1]
		return ok
	})

	// 1. Astra P1-15-06: session.archive_guarded requires token, never falls back to plain session.archive on older companions.
	if err := call(nil, "session.archive_guarded", map[string]any{"session_id": sid1}, nil); parityRPCCode(err) != "bad_request" {
		t.Fatalf("missing retirement_token err = %v (code=%q), want bad_request", err, parityRPCCode(err))
	}
	mu.Lock()
	legacyNoArchiveGuarded = true
	mu.Unlock()
	var archRes struct {
		Native string `json:"native"`
	}
	if err := call(nil, "session.archive_guarded", map[string]any{"session_id": sid1, "retirement_token": "tok-1"}, &archRes); err != nil {
		t.Fatalf("legacy companion archive_guarded err = %v", err)
	}
	if archRes.Native != "unsupported" {
		t.Fatalf("legacy companion archive_guarded native = %q, want unsupported", archRes.Native)
	}
	mu.Lock()
	if archCall != 0 {
		t.Fatalf("session.archive_guarded fell back to plain session.archive (%d calls)", archCall)
	}
	legacyNoArchiveGuarded = false
	mu.Unlock()

	// 2. Astra P1-15-07 + P2-15-01: session.archive_guarded serializes with session.send via inputTurn, and queued send cancels if close ran!
	aEnt, aRel := make(chan struct{}, 1), make(chan struct{})
	mu.Lock()
	archEntered, archRelease = aEnt, aRel
	sendCount = 0
	mu.Unlock()
	archDone := make(chan error, 1)
	go func() {
		archDone <- call(nil, "session.archive_guarded", map[string]any{"session_id": sid1, "retirement_token": "tok-valid"}, nil)
	}()
	select {
	case <-aEnt:
	case <-time.After(5 * time.Second):
		t.Fatal("rtA did not receive session.archive_guarded")
	}
	sendDone := make(chan error, 1)
	go func() {
		sendDone <- call(nil, "session.send", map[string]any{"session_id": sid1, "text": "queued during archive_guarded"}, nil)
	}()
	// Verify session.send queues behind session.archive_guarded's inputTurn (NO extra session.close — Astra P2-16-03!).
	select {
	case err := <-sendDone:
		t.Fatalf("session.send returned before archive_guarded released inputTurn: %v", err)
	case <-time.After(35 * time.Millisecond):
	}
	close(aRel)
	if err := <-archDone; err != nil {
		t.Fatalf("session.archive_guarded failed: %v", err)
	}
	if err := <-sendDone; parityRPCCode(err) != "cancelled" {
		t.Fatalf("queued send after archive_guarded err = %v (code=%q), want cancelled", err, parityRPCCode(err))
	}
	mu.Lock()
	if sendCount != 0 || guardedArchCalls != 1 {
		t.Fatalf("sendCount=%d guardedArchCalls=%d, want 0 and 1", sendCount, guardedArchCalls)
	}
	mu.Unlock()

	// 3. Carbon Part 2 P1-3: Unlisted non-Desktop runtime MUST NOT interfere with Desktop read or unclaimAtGen!
	rtNonDesk := dialFakeRuntime(t, rtSock, "r15-nondesk", map[string]any{
		"runtime": "other-rt", "name": "Other", "agent": "claude", "version": "1.0.0",
		"caps": map[string]any{"read": true, "send": true},
	}, nil, func(_ string, _ json.RawMessage) (any, error) {
		return nil, &rpc.Error{Code: "not_found", Message: "nope"}
	})
	defer rtNonDesk.conn.Close()
	if err := call(nil, "session.items", map[string]any{"session_id": sid2, "limit": 1}, nil); parityRPCCode(err) != "not_found" {
		t.Fatalf("Desktop missing read with unlisted non-Desktop peer err = %v (code=%q), want not_found", err, parityRPCCode(err))
	}

	// 4. Carbon Part 2 P1-2: Preempting/replacement Desktop instance registration clears stale b.known and b.unclaimed so new instance owns sid2!
	_ = rtA.conn.Close()
	rtA.peer.Close(nil)
	pollUntil(t, 5*time.Second, "rtA disconnected before replacement instance", func() bool {
		_, ok := listedSessions(t, call)[sid1]
		return !ok
	})
	rtA2 := dialFakeRuntime(t, rtSock, "r15-desk-a2", desktopHello("antigravity-desktop", "r15-inst-2", dirB, true, true), []any{
		map[string]any{
			"session_id": sid2, "title": "R15 A2", "status": proto.StatusIdle, "state": proto.StatusIdle, "rev": 2,
			"capabilities": map[string]any{"read": true, "send": true, "interrupt": true, "archive": true, "close": true, "reversible_close": true},
		},
	}, func(method string, raw json.RawMessage) (any, error) {
		if method == "session.items" {
			var p struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(raw, &p)
			if p.SessionID != sid2 {
				return nil, &rpc.Error{Code: "not_found", Message: "not here"}
			}
			return map[string]any{"items": []any{}, "to_seq": 0, "history": "h2"}, nil
		}
		if method == "session.interrupt" {
			return map[string]any{"ok": true, "settled": true}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	defer rtA2.conn.Close()
	pollUntil(t, 5*time.Second, "sid2 listed on preempting Desktop instance rtA2", func() bool {
		_, ok := listedSessions(t, call)[sid2]
		return ok
	})
	if err := call(nil, "session.items", map[string]any{"session_id": sid2, "limit": 1}, nil); err != nil {
		t.Fatalf("read after Desktop preemption failed (stale unclaimed?): %v", err)
	}

	// 5. Carbon Part 2 P2-2: session.a2a.wake with malformed explicit route MUST return route_unavailable (after idle stop).
	if err := call(nil, "session.retire_guarded", map[string]any{
		"session_id": sid2, "runtime_only": true, "stop_cause": proto.StopIdle, "expected_rev": int64(2), "has_expected_rev": true,
	}, nil); err != nil {
		t.Fatalf("retire_guarded sid2 before a2a.wake failed: %v", err)
	}
	if err := call(nil, "session.a2a.wake", map[string]any{
		"session_id": sid2, "text": "wake", "route": map[string]any{"kind": "runtime", "id": ""},
	}, nil); parityRPCCode(err) != "route_unavailable" {
		t.Fatalf("session.a2a.wake malformed route err = %v (code=%q), want route_unavailable", err, parityRPCCode(err))
	}

	// 6. Astra P1-15-11: Live-owner handover destination B going offline/disappearing MUST NOT receive the handed-over send!
	hoLiveSID := "ho-15151515-6666-4666-8666-666666666666"
	var bLiveSendCalls int
	var hoAEnt, hoARel chan struct{}
	rtLiveA := dialFakeRuntime(t, rtSock, "r15-ho-a", map[string]any{
		"runtime": "ho15-a", "name": "HO15 A", "agent": "claude", "version": "1.0.0",
		"caps": map[string]any{"read": true, "send": true},
	}, []any{
		map[string]any{"session_id": hoLiveSID, "title": "HO15 A", "status": proto.StatusIdle, "state": proto.StatusIdle},
	}, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.send" {
			mu.Lock()
			ent, rel := hoAEnt, hoARel
			mu.Unlock()
			if ent != nil {
				select {
				case ent <- struct{}{}:
				default:
				}
				<-rel
			}
			return nil, &rpc.Error{Code: "handover", Message: "moved"}
		}
		return map[string]any{"ok": true}, nil
	})
	defer rtLiveA.conn.Close()
	rtLiveB := dialFakeRuntime(t, rtSock, "r15-ho-b", map[string]any{
		"runtime": "ho15-b", "name": "HO15 B", "agent": "claude", "version": "1.0.0",
		"caps": map[string]any{"read": true, "send": true},
	}, []any{}, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.send" {
			mu.Lock()
			bLiveSendCalls++
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		}
		return nil, &rpc.Error{Code: "not_found", Message: "not here"}
	})
	defer rtLiveB.conn.Close()
	pollUntil(t, 5*time.Second, "hoLiveSID listed on rtLiveA", func() bool {
		_, ok := listedSessions(t, call)[hoLiveSID]
		return ok
	})
	// 6a. Live handover succeeds when B is live online owner.
	ent1, rel1 := make(chan struct{}, 1), make(chan struct{})
	mu.Lock()
	hoAEnt, hoARel = ent1, rel1
	mu.Unlock()
	hoCh := make(chan error, 1)
	go func() {
		hoCh <- call(nil, "session.send", map[string]any{"session_id": hoLiveSID, "text": "handed-over"}, nil)
	}()
	select {
	case <-ent1:
	case <-time.After(5 * time.Second):
		t.Fatal("rtLiveA did not receive send")
	}
	if err := rtLiveB.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []any{map[string]any{"session_id": hoLiveSID, "title": "HO15 B", "status": proto.StatusIdle, "state": proto.StatusIdle}},
	}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "rtLiveB owns hoLiveSID", func() bool {
		return listedSessions(t, call)[hoLiveSID].Title == "HO15 B"
	})
	close(rel1)
	if err := <-hoCh; err != nil {
		t.Fatalf("live handover to online B failed: %v", err)
	}
	mu.Lock()
	gotBLive := bLiveSendCalls
	bLiveSendCalls = 0
	mu.Unlock()
	if gotBLive != 1 {
		t.Fatalf("live handover to online B calls = %d, want 1", gotBLive)
	}
	// 6b. When B is offline, handover from leased A MUST NOT send to offline B and returns cleanly when ctx expires.
	hoLiveSID2 := "ho-15151515-7777-4777-8777-777777777777"
	if err := rtLiveA.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []any{map[string]any{"session_id": hoLiveSID2, "title": "HO15 A2", "status": proto.StatusIdle, "state": proto.StatusIdle}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := rtLiveB.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []any{map[string]any{"session_id": hoLiveSID2, "title": "HO15 B2", "status": proto.StatusOffline, "state": proto.StatusOffline}},
	}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "hoLiveSID2 listed on rtLiveA", func() bool {
		_, ok := listedSessions(t, call)[hoLiveSID2]
		return ok
	})
	mu.Lock()
	hoAEnt, hoARel = nil, nil
	mu.Unlock()
	hoCtx, hoCancel := context.WithTimeout(t.Context(), 350*time.Millisecond)
	defer hoCancel()
	if err := call(hoCtx, "session.send", map[string]any{
		"session_id": hoLiveSID2, "text": "handed-over-offline",
		"route": map[string]any{"kind": "runtime", "id": "ho15-a/" + hoLiveSID2},
	}, nil); err == nil {
		t.Fatal("handover with offline B unexpectedly succeeded")
	}
	mu.Lock()
	gotBLive2 := bLiveSendCalls
	mu.Unlock()
	if gotBLive2 != 0 {
		t.Fatalf("handover dispatched to offline B: calls=%d, want 0", gotBLive2)
	}
}

func TestDesktopR16Hardening(t *testing.T) {
	dir, _, call := newDesktopParityNode(t, &herdrMock{}, true)
	rtSock := filepath.Join(dir, "runtime.sock")
	dirA := filepath.Join(dir, "r16-a")
	dirB := filepath.Join(dir, "r16-b")
	sid1 := "desktop-agy-16161616-1111-4111-8111-111111111111"
	sid2 := "desktop-agy-16161616-2222-4222-8222-222222222222"

	var mu sync.Mutex
	var archEnt, archRel chan struct{}
	var sendCalls, archCalls int
	rt1 := dialFakeRuntime(t, rtSock, "r16-d1", desktopHello("antigravity-desktop", "r16-same-inst", dirA, true, true), []any{
		map[string]any{
			"session_id": sid1, "title": "R16 One", "status": proto.StatusIdle, "state": proto.StatusIdle, "rev": 2,
			"capabilities": map[string]any{"read": true, "send": true, "archive": true, "close": true, "reversible_close": true},
		},
	}, func(method string, raw json.RawMessage) (any, error) {
		switch method {
		case "session.archive":
			mu.Lock()
			archCalls++
			ent, rel := archEnt, archRel
			mu.Unlock()
			if ent != nil {
				select {
				case ent <- struct{}{}:
				default:
				}
				<-rel
			}
			return map[string]any{"native": "done"}, nil
		case "session.send":
			mu.Lock()
			sendCalls++
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		case "session.verify":
			return map[string]any{"active": false, "exists": false, "verified": true, "session_id": sid1}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	defer rt1.conn.Close()
	pollUntil(t, 5*time.Second, "sid1 listed on rt1", func() bool {
		_, ok := listedSessions(t, call)[sid1]
		return ok
	})

	// 1. Carbon Part 1 P1-1 + Astra P1-16-06: Plain session.archive holds inputTurn + bumps closeGen so queued send cancels!
	ent1, rel1 := make(chan struct{}, 1), make(chan struct{})
	mu.Lock()
	archEnt, archRel = ent1, rel1
	mu.Unlock()
	archErrCh := make(chan error, 1)
	go func() {
		archErrCh <- call(nil, "session.archive", map[string]any{"session_id": sid1}, nil)
	}()
	select {
	case <-ent1:
	case <-time.After(5 * time.Second):
		t.Fatal("rt1 did not receive session.archive")
	}
	sendErrCh := make(chan error, 1)
	go func() {
		sendErrCh <- call(nil, "session.send", map[string]any{"session_id": sid1, "text": "queued during plain archive"}, nil)
	}()
	select {
	case err := <-sendErrCh:
		t.Fatalf("session.send returned before session.archive released inputTurn: %v", err)
	case <-time.After(35 * time.Millisecond):
	}
	close(rel1)
	if err := <-archErrCh; err != nil {
		t.Fatalf("session.archive failed: %v", err)
	}
	if err := <-sendErrCh; parityRPCCode(err) != "cancelled" {
		t.Fatalf("queued send during plain archive err = %v (code=%q), want cancelled", err, parityRPCCode(err))
	}
	mu.Lock()
	if sendCalls != 0 || archCalls != 1 {
		t.Fatalf("plain archive race: sendCalls=%d archCalls=%d, want 0 and 1", sendCalls, archCalls)
	}
	mu.Unlock()

	// 2. Carbon Part 2 P1-1: Same-instance Desktop reconnect with DIFFERENT DataDir purges stale b.known entries!
	_ = rt1.conn.Close()
	rt1.peer.Close(nil)
	rt1Reconn := dialFakeRuntime(t, rtSock, "r16-d1-dirb", desktopHello("antigravity-desktop", "r16-same-inst", dirB, true, true), []any{
		map[string]any{
			"session_id": sid2, "title": "R16 DirB", "status": proto.StatusIdle, "state": proto.StatusIdle, "rev": 1,
			"capabilities": map[string]any{"read": true, "send": true, "archive": true, "close": true, "reversible_close": true},
		},
	}, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.verify" {
			return map[string]any{"active": false, "exists": false, "verified": true, "session_id": sid1}, nil
		}
		if method == "session.items" {
			return nil, &rpc.Error{Code: "not_found", Message: "not in dirB"}
		}
		return map[string]any{"ok": true}, nil
	})
	defer rt1Reconn.conn.Close()
	pollUntil(t, 5*time.Second, "sid2 listed on dirB reconnect", func() bool {
		_, ok := listedSessions(t, call)[sid2]
		return ok
	})
	if err := call(nil, "session.send", map[string]any{"session_id": sid1, "text": "stale dirA sid"}, nil); parityRPCCode(err) != "not_found" {
		t.Fatalf("same-instance DataDir switch did not purge b.known for sid1: err=%v (code=%q), want not_found", err, parityRPCCode(err))
	}

	// 3. Astra P1-16-09: Live handover rejects archived destination row (runtimereg.LiveSessionRow)!
	hoArchSID := "ho-16161616-3333-4333-8333-333333333333"
	var archDestSends int
	rtHoA := dialFakeRuntime(t, rtSock, "r16-ho-a", map[string]any{
		"runtime": "ho16-a", "name": "HO16 A", "agent": "claude", "version": "1.0.0",
		"caps": map[string]any{"read": true, "send": true},
	}, []any{
		map[string]any{"session_id": hoArchSID, "title": "HO16 A", "status": proto.StatusIdle, "state": proto.StatusIdle},
	}, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.send" {
			return nil, &rpc.Error{Code: "handover", Message: "moved"}
		}
		return map[string]any{"ok": true}, nil
	})
	defer rtHoA.conn.Close()
	rtHoB := dialFakeRuntime(t, rtSock, "r16-ho-b", map[string]any{
		"runtime": "ho16-b", "name": "HO16 B", "agent": "claude", "version": "1.0.0",
		"caps": map[string]any{"read": true, "send": true},
	}, []any{
		map[string]any{"session_id": hoArchSID, "title": "HO16 B Archived", "status": proto.StatusIdle, "state": proto.StatusIdle, "archived": true},
	}, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.send" {
			mu.Lock()
			archDestSends++
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		}
		return nil, &rpc.Error{Code: "not_found", Message: "no"}
	})
	defer rtHoB.conn.Close()
	pollUntil(t, 5*time.Second, "hoArchSID listed on rtHoA", func() bool {
		_, ok := listedSessions(t, call)[hoArchSID]
		return ok
	})
	hoCtx, hoCancel := context.WithTimeout(t.Context(), 350*time.Millisecond)
	defer hoCancel()
	if err := call(hoCtx, "session.send", map[string]any{
		"session_id": hoArchSID, "text": "must not hit archived dest",
		"route": map[string]any{"kind": "runtime", "id": "ho16-a/" + hoArchSID},
	}, nil); err == nil {
		t.Fatal("handover into archived destination unexpectedly succeeded")
	}
	mu.Lock()
	if archDestSends != 0 {
		t.Fatalf("handover dispatched %d sends to archived destination, want 0", archDestSends)
	}
	mu.Unlock()
}

func TestDesktopLifecycleR17Hardening(t *testing.T) {
	dir, _, call := newDesktopParityNode(t, &herdrMock{}, true)
	rtSock := filepath.Join(dir, "runtime.sock")
	dirA := filepath.Join(dir, "r17-a")
	dirB := filepath.Join(dir, "r17-b")

	// 1. Astra P1-17-09 + P2-17-03: Historical handover MUST reject a peer that lists an archived row
	// EVEN WHEN that peer returns a positive session.items response!
	hoArchSID := "ho-17171717-1111-4111-8111-111111111111"
	var mu sync.Mutex
	archDestItems, archDestSends := 0, 0
	rtHoA := dialFakeRuntime(t, rtSock, "r17-ho-a", map[string]any{
		"runtime": "ho17-a", "name": "HO17 A", "agent": "claude", "version": "1.0.0",
		"caps": map[string]any{"read": true, "send": true},
	}, []any{
		map[string]any{"session_id": hoArchSID, "title": "HO17 A", "status": proto.StatusIdle, "state": proto.StatusIdle},
	}, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.send" {
			return nil, &rpc.Error{Code: "handover", Message: "moved"}
		}
		return map[string]any{"ok": true}, nil
	})
	defer rtHoA.conn.Close()
	rtHoB := dialFakeRuntime(t, rtSock, "r17-ho-b", map[string]any{
		"runtime": "ho17-b", "name": "HO17 B", "agent": "claude", "version": "1.0.0",
		"caps": map[string]any{"read": true, "send": true},
	}, []any{
		map[string]any{"session_id": hoArchSID, "title": "HO17 B Archived", "status": proto.StatusIdle, "state": proto.StatusIdle, "archived": true},
	}, func(method string, _ json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		if method == "session.items" {
			archDestItems++
			return map[string]any{"items": []any{map[string]any{"id": "1#0", "seq": 1, "role": "user", "kind": "text", "text": "old"}}}, nil
		}
		if method == "session.send" {
			archDestSends++
			return map[string]any{"ok": true}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	defer rtHoB.conn.Close()
	pollUntil(t, 5*time.Second, "hoArchSID listed on rtHoA", func() bool {
		_, ok := listedSessions(t, call)[hoArchSID]
		return ok
	})
	hoCtx, hoCancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
	defer hoCancel()
	if err := call(hoCtx, "session.send", map[string]any{
		"session_id": hoArchSID, "text": "must not hit archived dest with positive items",
		"route": map[string]any{"kind": "runtime", "id": "ho17-a/" + hoArchSID},
	}, nil); err == nil {
		t.Fatal("P1-17-09: historical handover succeeded against archived destination with positive session.items")
	}
	mu.Lock()
	if archDestSends != 0 || archDestItems != 0 {
		t.Fatalf("P1-17-09: archived dest received sends=%d items=%d, want 0 and 0", archDestSends, archDestItems)
	}
	mu.Unlock()

	// 2. Carbon Part 2 P1-1: Desktop historical handover excludes handoverFrom in checkDispatchLocked and succeeds!
	deskHoSID := "desktop-agy-17171717-2222-4222-8222-222222222222"
	var deskHoDestSends int
	rtDeskFrom := dialFakeRuntime(t, rtSock, "r17-desk-from", desktopHello("antigravity-desktop", "r17-desk-from", dirA, true, true), []any{
		map[string]any{
			"session_id": deskHoSID, "title": "Desk From", "status": proto.StatusIdle, "state": proto.StatusIdle, "rev": 1,
			"capabilities": map[string]any{"read": true, "send": true, "archive": true, "close": true, "reversible_close": true},
		},
	}, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.send" {
			return nil, &rpc.Error{Code: "handover", Message: "moved"}
		}
		if method == "session.verify" {
			return map[string]any{"active": true, "exists": true, "verified": true, "session_id": deskHoSID}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	defer rtDeskFrom.conn.Close()
	rtDeskTo := dialFakeRuntime(t, rtSock, "r17-desk-to", desktopHello("antigravity-desktop-2", "r17-desk-to", dirB, true, true), []any{}, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.verify" {
			return map[string]any{"active": false, "exists": false, "verified": true, "session_id": deskHoSID}, nil
		}
		if method == "session.items" {
			return map[string]any{"items": []any{map[string]any{"id": "1#0", "seq": 1, "role": "user", "kind": "text", "text": "hist"}}}, nil
		}
		if method == "session.send" {
			mu.Lock()
			deskHoDestSends++
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	defer rtDeskTo.conn.Close()
	pollUntil(t, 5*time.Second, "deskHoSID listed on rtDeskFrom", func() bool {
		_, ok := listedSessions(t, call)[deskHoSID]
		return ok
	})
	if err := call(nil, "session.send", map[string]any{"session_id": deskHoSID, "text": "handover to unlisted desktop peer"}, nil); err != nil {
		t.Fatalf("Carbon Part 2 P1-1: Desktop historical handover failed: %v", err)
	}
	mu.Lock()
	if deskHoDestSends != 1 {
		t.Fatalf("Carbon Part 2 P1-1: Desktop historical handover dest sends=%d, want 1", deskHoDestSends)
	}
	mu.Unlock()

	// 3. Astra P1-17-08: Concurrently connected gen-0 non-Desktop runtimes A and B MUST NOT cross-inherit echo client_msg_ids!
	echoSID := "gen0-echo-17171717-3333-4333-8333-333333333333"
	rtEchoA := dialFakeRuntime(t, rtSock, "r17-echo-a", map[string]any{
		"runtime": "echo17-a", "name": "Echo17 A", "agent": "claude", "version": "1.0.0",
		"caps": map[string]any{"read": true, "send": true},
	}, []any{
		map[string]any{"session_id": echoSID, "title": "Echo A", "status": proto.StatusWorking, "state": proto.StatusWorking, "updated_at": time.Now().UTC().Format(time.RFC3339Nano)},
	}, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.send" {
			return map[string]any{"ok": true}, nil
		}
		return map[string]any{"items": []any{map[string]any{"id": "line-1#0", "seq": 1, "role": "user", "kind": "text", "text": "secret echo from A"}}}, nil
	})
	defer rtEchoA.conn.Close()
	pollUntil(t, 5*time.Second, "echoSID listed on rtEchoA", func() bool {
		_, ok := listedSessions(t, call)[echoSID]
		return ok
	})
	if err := call(nil, "session.send", map[string]any{
		"session_id": echoSID, "text": "secret echo from A", "client_msg_id": "cmid-owner-a",
	}, nil); err != nil {
		t.Fatalf("session.send on rtEchoA failed: %v", err)
	}
	// Now rtEchoB connects (with higher priority working status while rtEchoA drops to idle, staying connected!).
	rtEchoB := dialFakeRuntime(t, rtSock, "r17-echo-b", map[string]any{
		"runtime": "echo17-b", "name": "Echo17 B", "agent": "claude", "version": "1.0.0",
		"caps": map[string]any{"read": true, "send": true},
	}, []any{
		map[string]any{"session_id": echoSID, "title": "Echo B", "status": proto.StatusWorking, "state": proto.StatusWorking, "updated_at": time.Now().UTC().Add(time.Second).Format(time.RFC3339Nano)},
	}, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.items" {
			return map[string]any{"items": []any{map[string]any{"id": "line-1#0", "seq": 1, "role": "user", "kind": "text", "text": "secret echo from A"}}}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	defer rtEchoB.conn.Close()
	if err := rtEchoA.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{
		map[string]any{"session_id": echoSID, "title": "Echo A", "status": proto.StatusIdle, "state": proto.StatusIdle},
	}}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "rtEchoB becomes owner of echoSID", func() bool {
		return listedSessions(t, call)[echoSID].Title == "Echo B"
	})
	var itemsOut struct {
		Items []proto.Item `json:"items"`
	}
	if err := call(nil, "session.items", map[string]any{"session_id": echoSID}, &itemsOut); err != nil {
		t.Fatalf("session.items on rtEchoB failed: %v", err)
	}
	if len(itemsOut.Items) != 1 || itemsOut.Items[0].ClientMsgID != "" {
		t.Fatalf("P1-17-08: rtEchoB inherited rtEchoA's gen-0 echo client_msg_id: %+v", itemsOut.Items)
	}

	// 4. Astra P2-17-01: Unlisted Desktop probe winner is remembered in b.known so scoped echo lookup succeeds!
	unlistedSID := "desktop-agy-17171717-4444-4444-8444-444444444444"
	_ = rtDeskFrom.conn.Close()
	rtDeskFrom.peer.Close(nil)
	_ = rtDeskTo.conn.Close()
	rtDeskTo.peer.Close(nil)
	rtProbeWin := dialFakeRuntime(t, rtSock, "r17-probe-win", desktopHello("antigravity-desktop", "r17-probe-win", dirA, true, true), []any{}, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.verify" {
			return map[string]any{"active": false, "exists": true, "verified": true, "session_id": unlistedSID}, nil
		}
		if method == "session.items" {
			return map[string]any{"items": []any{map[string]any{"id": "p1#0", "seq": 1, "role": "user", "kind": "text", "text": "probe win msg"}}}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	defer rtProbeWin.conn.Close()
	if err := call(nil, "session.send", map[string]any{
		"session_id": unlistedSID, "text": "probe win msg", "client_msg_id": "cmid-probe-win",
	}, nil); err != nil {
		t.Fatalf("P2-17-01: send to unlisted Desktop probe winner failed: %v", err)
	}
	var probeItems struct {
		Items []proto.Item `json:"items"`
	}
	if err := call(nil, "session.items", map[string]any{"session_id": unlistedSID}, &probeItems); err != nil {
		t.Fatalf("P2-17-01: items from unlisted Desktop probe winner failed: %v", err)
	}
	if len(probeItems.Items) != 1 || probeItems.Items[0].ClientMsgID != "cmid-probe-win" {
		t.Fatalf("P2-17-01: unlisted Desktop probe winner did not bind echo: %+v", probeItems.Items)
	}
	// Duplicate send_unseen must recognize the bound echo on the remembered probe winner (ok, without re-sending!).
	if err := call(nil, proto.MethodSessionSendUnseen, map[string]any{
		"session_id": unlistedSID, "text": "probe win msg", "client_msg_id": "cmid-probe-win",
	}, nil); err != nil {
		t.Fatalf("P2-17-01: send_unseen on remembered Desktop probe winner failed: %v", err)
	}
}

func TestAgyDesktopR18SameInstanceReconnectAndEchoIsolation(t *testing.T) {
	dir, _, call := newDesktopParityNode(t, &herdrMock{}, true)
	rtSock := filepath.Join(dir, "runtime.sock")
	dirA := filepath.Join(dir, "r18-a")
	sid := "desktop-agy-18181818-5555-4555-8555-555555555555"

	// 1. Carbon Part 2 P1-1 + Astra R18-07: Same-instance Desktop socket reconnect (c1 -> c2, identical instance & data_dir)
	// must NOT brick unlisted/closed/archived Desktop sessions with runtime_away!
	rt1 := dialFakeRuntime(t, rtSock, "r18-same-inst-1", desktopHello("antigravity-desktop", "r18-inst-same", dirA, true, true), []any{}, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.verify" {
			return map[string]any{"active": false, "exists": true, "verified": true, "session_id": sid}, nil
		}
		if method == "session.items" {
			return map[string]any{"items": []any{map[string]any{"id": "c1#0", "seq": 1, "role": "user", "kind": "text", "text": "before reconnect"}}}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	// Verified Desktop write probes session.verify and remembers c1 as owner in b.known.
	if err := call(nil, "session.send", map[string]any{"session_id": sid, "text": "seed owner on c1"}, nil); err != nil {
		t.Fatalf("initial unlisted session.send via c1 failed: %v", err)
	}
	var items1 struct {
		Items []proto.Item `json:"items"`
	}
	if err := call(nil, "session.items", map[string]any{"session_id": sid}, &items1); err != nil {
		t.Fatalf("initial unlisted session.items via c1 failed: %v", err)
	}
	if len(items1.Items) != 1 || items1.Items[0].Text != "before reconnect" {
		t.Fatalf("initial items via c1 = %+v", items1.Items)
	}
	// Disconnect c1 and confirm sid reports runtime_away while no Desktop companion is connected.
	_ = rt1.conn.Close()
	rt1.peer.Close(nil)
	pollUntil(t, 5*time.Second, "c1 disconnected so sid reports runtime_away while offline", func() bool {
		err := call(nil, "session.items", map[string]any{"session_id": sid}, nil)
		var re *rpc.Error
		return errors.As(err, &re) && re.Code == "runtime_away"
	})

	var unarchCalls, sendCalls, itemCalls atomic.Int32
	rt2 := dialFakeRuntime(t, rtSock, "r18-same-inst-2", desktopHello("antigravity-desktop", "r18-inst-same", dirA, true, true), []any{}, func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "session.verify":
			return map[string]any{"active": false, "exists": true, "verified": true, "session_id": sid}, nil
		case "session.unarchive":
			unarchCalls.Add(1)
			return map[string]any{"ok": true}, nil
		case "session.send":
			sendCalls.Add(1)
			return map[string]any{"ok": true}, nil
		case "session.items":
			itemCalls.Add(1)
			return map[string]any{"items": []any{map[string]any{"id": "c2#0", "seq": 1, "role": "user", "kind": "text", "text": "after reconnect"}}}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	defer rt2.conn.Close()

	if err := call(nil, "session.unarchive", map[string]any{"session_id": sid}, nil); err != nil {
		t.Fatalf("R18-07: session.unarchive after same-instance reconnect failed: %v", err)
	}
	if err := call(nil, "session.send", map[string]any{"session_id": sid, "text": "hello after reconnect"}, nil); err != nil {
		t.Fatalf("R18-07: session.send after same-instance reconnect failed: %v", err)
	}
	var items2 struct {
		Items []proto.Item `json:"items"`
	}
	if err := call(nil, "session.items", map[string]any{"session_id": sid}, &items2); err != nil {
		t.Fatalf("R18-07: session.items after same-instance reconnect failed: %v", err)
	}
	if unarchCalls.Load() != 1 || sendCalls.Load() != 1 || itemCalls.Load() != 1 || len(items2.Items) != 1 || items2.Items[0].Text != "after reconnect" {
		t.Fatalf("R18-07 counts=(unarch=%d send=%d items=%d) items=%+v", unarchCalls.Load(), sendCalls.Load(), itemCalls.Load(), items2.Items)
	}
	_ = rt2.conn.Close()
	rt2.peer.Close(nil)

	// 2. Carbon Part 2 P2-1: Single-peer unverified fast-path (probe_owner=false) does NOT remember unproven owner on not_found.
	unprovenSID := "desktop-agy-18181818-6666-4666-8666-666666666666"
	listedDummy := "desktop-agy-18181818-7777-4777-8777-777777777777"
	rtNoProbe := dialFakeRuntime(t, rtSock, "r18-no-probe", desktopHello("antigravity-desktop", "r18-no-probe", dirA, false, true), []any{
		map[string]any{"session_id": listedDummy, "title": "NoProbe Dummy", "status": proto.StatusIdle, "state": proto.StatusIdle},
	}, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.items" {
			return nil, &rpc.Error{Code: "not_found", Message: "unknown session"}
		}
		return map[string]any{"ok": true}, nil
	})
	pollUntil(t, 5*time.Second, "rtNoProbe listed and rt2 gone", func() bool {
		_, ok := listedSessions(t, call)[listedDummy]
		return ok
	})
	err := call(nil, "session.items", map[string]any{"session_id": unprovenSID}, nil)
	var reNP *rpc.Error
	if !errors.As(err, &reNP) || reNP.Code != "not_found" {
		t.Fatalf("unverified fast-path expected not_found, got: %v", err)
	}
	_ = rtNoProbe.conn.Close()
	rtNoProbe.peer.Close(nil)
	pollUntil(t, 5*time.Second, "rtNoProbe removed without leaving stale b.known entry", func() bool {
		err := call(nil, "session.items", map[string]any{"session_id": unprovenSID}, nil)
		var re *rpc.Error
		return err != nil && (!errors.As(err, &re) || re.Code != "runtime_away")
	})

	// 3. Astra R18-08: Gen-0 send_unseen must not adopt another runtime's echo receipt via checkEchoOwned!
	echoSID := "r18-echo-iso-1"
	var bSends atomic.Int32
	rtA := dialFakeRuntime(t, rtSock, "r18-echo-a", map[string]any{
		"runtime": "r18-echo-a", "name": "Echo A", "agent": "claude",
		"caps": map[string]any{"send": true},
	}, []any{
		map[string]any{"session_id": echoSID, "title": "Echo A", "status": proto.StatusIdle, "state": proto.StatusIdle},
	}, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.items" {
			return map[string]any{"items": []any{map[string]any{"id": "a#0", "seq": 1, "role": "user", "kind": "text", "text": "isolated prompt"}}}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	defer rtA.conn.Close()
	pollUntil(t, 5*time.Second, "rtA owns echoSID", func() bool {
		return listedSessions(t, call)[echoSID].Title == "Echo A"
	})
	if err := call(nil, "session.send", map[string]any{"session_id": echoSID, "text": "isolated prompt", "client_msg_id": "cmid-r18-iso"}, nil); err != nil {
		t.Fatalf("send to rtA failed: %v", err)
	}
	if err := call(nil, "session.items", map[string]any{"session_id": echoSID}, nil); err != nil {
		t.Fatalf("items on rtA failed: %v", err)
	}
	// Connect rtB owning the same session ID at gen 0 (with rtA disconnected or superseded).
	_ = rtA.conn.Close()
	rtA.peer.Close(nil)
	rtB := dialFakeRuntime(t, rtSock, "r18-echo-b", map[string]any{
		"runtime": "r18-echo-b", "name": "Echo B", "agent": "claude",
		"caps": map[string]any{"send": true},
	}, []any{
		map[string]any{"session_id": echoSID, "title": "Echo B", "status": proto.StatusIdle, "state": proto.StatusIdle},
	}, func(method string, _ json.RawMessage) (any, error) {
		if method == "session.send" || method == proto.MethodSessionSendUnseen {
			bSends.Add(1)
		}
		return map[string]any{"ok": true}, nil
	})
	defer rtB.conn.Close()
	pollUntil(t, 5*time.Second, "rtB owns echoSID", func() bool {
		return listedSessions(t, call)[echoSID].Title == "Echo B"
	})
	err = call(nil, proto.MethodSessionSendUnseen, map[string]any{
		"session_id": echoSID, "text": "isolated prompt", "client_msg_id": "cmid-r18-iso",
	}, nil)
	var reEcho *rpc.Error
	if !errors.As(err, &reEcho) || reEcho.Code != "echo_unconfirmed" {
		t.Fatalf("R18-08: rtB send_unseen must reject echo_unconfirmed rather than adopting rtA's receipt, got err=%v (bSends=%d)", err, bSends.Load())
	}
	if bSends.Load() != 0 {
		t.Fatalf("R18-08: rtB unexpectedly dispatched %d sends", bSends.Load())
	}
}
