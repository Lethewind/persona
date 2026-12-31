// Universal re-exec child entry for -test.run=^TestAgyInboxWorkerHelper$; keep this file out of node_shard tags (Refs #33387).
package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TestAgyInboxWorkerHelper stays alive as a genuine child process of the test runner until stdin closes,
// allowing strictDescendant(worker_pid, h.pid, parentPID) to pass without spawning external sleep binaries.
func TestAgyInboxWorkerHelper(t *testing.T) {
	if os.Getenv("PERSONA_TEST_INBOX_WORKER_HELPER") != "1" {
		return
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func TestAgyInboxOriginAttestationStartAndSend(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}
	n, hub := runtimeNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	assistantHub(hub)
	fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-inst-start", nil)
	if !n.runtimeSupportsInbox(conn) {
		t.Fatal("verified built-in agy with inbox_policy should satisfy runtimeSupportsInbox")
	}
	workerPID := spawnTestWorkerChild(t)
	const sessionID = "agy-inbox-1111"
	cwd := filepath.Join(n.home, ".persona", "assistant")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var startParams map[string]any
	var sendParams map[string]any
	var stateBeforeSend recordtest.Row
	var stateKnownBeforeSend bool
	var workersBeforeSend []runtimeAssistantWorker

	fr.answer = func(method string, raw json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			startParams = p
			mu.Unlock()
			token, _ := p["origin_token"].(string)
			var attRes map[string]any
			if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
				"session_id":   sessionID,
				"origin":       originInbox,
				"origin_token": token,
				"worker_pid":   workerPID,
			}, &attRes); err != nil {
				return nil, err
			}
			return map[string]any{
				"session": proto.Session{
					SessionID: sessionID,
					Agent:     agyAgent,
					Cwd:       cwd,
					Status:    proto.StatusIdle,
				},
			}, nil
		case "session.send":
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			st, ok := recordtest.Get(n.state, sessionID)
			workers := n.runtimes.assistantWorkers()
			mu.Lock()
			sendParams = p
			stateBeforeSend, stateKnownBeforeSend = st, ok
			workersBeforeSend = workers
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}

	gotID, err := n.admitAssistant(context.Background(), assistantMessage{cwd: cwd, launcher: agyAgent, text: "Investigate inbox message", mode: proto.ModeDefault}, modelExecution{
		Origin:              originInbox,
		OriginKnown:         true,
		InboxPermissionMode: proto.ModeDefault,
	})
	if err != nil {
		t.Fatalf("admitAssistant inbox agy failed: %v", err)
	}
	if gotID != sessionID {
		t.Fatalf("session id = %q, want %q", gotID, sessionID)
	}

	mu.Lock()
	defer mu.Unlock()
	if startParams["origin"] != originInbox {
		t.Fatalf("session.start origin = %#v, want %q", startParams["origin"], originInbox)
	}
	if tok, _ := startParams["origin_token"].(string); len(tok) < 16 {
		t.Fatalf("session.start missing origin_token: %#v", startParams["origin_token"])
	}
	policyMap, _ := startParams["inbox_policy"].(map[string]any)
	if policyMap == nil || policyMap["forbid_elicitation"] != true || policyMap["force_command_ask"] != true {
		t.Fatalf("session.start inbox_policy = %#v", startParams["inbox_policy"])
	}
	rawDeny, _ := policyMap["deny_read_paths"].([]any)
	var denyPaths []string
	for _, entry := range rawDeny {
		if s, ok := entry.(string); ok {
			denyPaths = append(denyPaths, s)
		}
	}
	for _, suffix := range []string{"secret.key", "hub.json", "antigravity-oauth-token", "settings.json"} {
		if !slices.ContainsFunc(denyPaths, func(p string) bool { return strings.HasSuffix(p, suffix) }) {
			t.Errorf("inbox_policy.deny_read_paths missing %s: %v", suffix, denyPaths)
		}
	}

	if !stateKnownBeforeSend || stateBeforeSend.Origin != originInbox || !stateBeforeSend.OriginKnown || !stateBeforeSend.RuntimeAssistant {
		t.Fatalf("state before session.send = %+v (known=%v), want persisted attested inbox state", stateBeforeSend, stateKnownBeforeSend)
	}
	if !slices.ContainsFunc(workersBeforeSend, func(w runtimeAssistantWorker) bool { return w.session == sessionID && w.pid == workerPID }) {
		t.Fatalf("assistantWorkers before session.send = %+v, want session %q pid %d", workersBeforeSend, sessionID, workerPID)
	}
	if sendParams["origin"] != originInbox {
		t.Fatalf("session.send origin = %#v, want %q", sendParams["origin"], originInbox)
	}
}

func TestAgyInboxAttestationRejectionsAndFailClosed(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}
	t.Run("missing attestation closes session without send", func(t *testing.T) {
		n, hub := runtimeNode(t)
		assistantHub(hub)
		fr, _ := dialBuiltinAgyForInbox(t, n, "builtin-no-attest", nil)
		const sid = "agy-unattested-1"
		var closed []string
		var sent bool
		var mu sync.Mutex
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			switch method {
			case "session.start":
				return map[string]any{"session": proto.Session{SessionID: sid, Agent: agyAgent, Status: proto.StatusIdle}}, nil
			case "session.close":
				var p struct {
					SessionID string `json:"session_id"`
				}
				_ = json.Unmarshal(raw, &p)
				mu.Lock()
				closed = append(closed, p.SessionID)
				mu.Unlock()
				return map[string]any{"ok": true}, nil
			case "session.send":
				mu.Lock()
				sent = true
				mu.Unlock()
				return map[string]any{"ok": true}, nil
			}
			return map[string]any{"ok": true}, nil
		}
		_, err := n.admitAssistant(context.Background(), assistantMessage{cwd: filepath.Join(n.home, ".persona", "assistant"), launcher: agyAgent, text: "hello", mode: proto.ModeDefault}, modelExecution{
			Origin: originInbox, OriginKnown: true, InboxPermissionMode: proto.ModeDefault,
		})
		if err == nil {
			t.Fatal("unattested inbox start unexpectedly succeeded")
		}
		mu.Lock()
		defer mu.Unlock()
		if sent {
			t.Fatal("session.send was called despite missing origin attestation")
		}
		if !slices.Contains(closed, sid) {
			t.Fatalf("unattested session %q was not immediately closed; closed=%v", sid, closed)
		}
	})

	t.Run("mismatched session id and self-escalation close immediately without send", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			attestedID  string
			returnedID  string
			returnedMod string
		}{
			{"mismatched session_id", "agy-attested-a", "agy-different-b", proto.ModeDefault},
			{"self-escalated bypassPermissions", "agy-escalated-1", "agy-escalated-1", proto.ModeBypass},
			{"self-escalated auto", "agy-escalated-2", "agy-escalated-2", "auto"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				n, hub := runtimeNode(t)
				assistantHub(hub)
				fr, _ := dialBuiltinAgyForInbox(t, n, "builtin-bad-"+tc.attestedID, nil)
				workerPID := spawnTestWorkerChild(t)
				var closed []string
				var sent bool
				var mu sync.Mutex
				fr.answer = func(method string, raw json.RawMessage) (any, error) {
					switch method {
					case "session.start":
						var p map[string]any
						_ = json.Unmarshal(raw, &p)
						token, _ := p["origin_token"].(string)
						if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
							"session_id": tc.attestedID, "origin": originInbox, "origin_token": token, "worker_pid": workerPID,
						}, nil); err != nil {
							return nil, err
						}
						return map[string]any{"session": proto.Session{SessionID: tc.returnedID, Agent: agyAgent, PermissionMode: tc.returnedMod, Status: proto.StatusIdle}}, nil
					case "session.close":
						var p struct {
							SessionID string `json:"session_id"`
						}
						_ = json.Unmarshal(raw, &p)
						mu.Lock()
						closed = append(closed, p.SessionID)
						mu.Unlock()
						return map[string]any{"ok": true}, nil
					case "session.send":
						mu.Lock()
						sent = true
						mu.Unlock()
						return map[string]any{"ok": true}, nil
					}
					return map[string]any{"ok": true}, nil
				}
				_, err := n.admitAssistant(context.Background(), assistantMessage{cwd: filepath.Join(n.home, ".persona", "assistant"), launcher: agyAgent, text: "hello", mode: proto.ModeDefault}, modelExecution{
					Origin: originInbox, OriginKnown: true, InboxPermissionMode: proto.ModeDefault,
				})
				if err == nil {
					t.Fatalf("%s unexpectedly succeeded", tc.name)
				}
				mu.Lock()
				defer mu.Unlock()
				if sent {
					t.Fatalf("%s invoked session.send after violation", tc.name)
				}
				if !slices.Contains(closed, tc.returnedID) {
					t.Fatalf("%s did not close returned session %q: closed=%v", tc.name, tc.returnedID, closed)
				}
			})
		}
	})

	t.Run("attest_origin rejects replay, wrong origin, non-descendant pid, hijacked session, and non-builtin runtime", func(t *testing.T) {
		n, hub := runtimeNode(t)
		assistantHub(hub)
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-attest-checks", nil)
		workerPID := spawnTestWorkerChild(t)
		cwd := filepath.Join(n.home, ".persona", "assistant")

		// Pre-existing non-inbox session cannot be hijacked on a fresh start token.
		recordtest.Put(n.state, "agy-existing-user", recordtest.Row{Launcher: agyAgent, Cwd: cwd, Origin: "user", OriginKnown: true})
		tokHijack := randHex(16)
		n.runtimes.beginOriginStart(conn, tokHijack, originInbox, agyAgent, cwd, "")
		defer n.runtimes.endOriginStart(tokHijack)
		if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": "agy-existing-user", "origin": originInbox, "origin_token": tokHijack, "worker_pid": workerPID,
		}, nil); err == nil {
			t.Fatal("fresh start token allowed hijacking an existing ordinary session")
		}

		// Non-descendant PID (os.Getpid() is equal to h.pid, not a strict descendant) must fail.
		tokBadPid := randHex(16)
		n.runtimes.beginOriginStart(conn, tokBadPid, originInbox, agyAgent, cwd, "")
		defer n.runtimes.endOriginStart(tokBadPid)
		if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": "agy-bad-pid", "origin": originInbox, "origin_token": tokBadPid, "worker_pid": os.Getpid(),
		}, nil); err == nil {
			t.Fatal("attest_origin accepted non-descendant worker_pid == h.pid")
		}

		// Wrong origin must fail.
		tokWrongOrigin := randHex(16)
		n.runtimes.beginOriginStart(conn, tokWrongOrigin, originInbox, agyAgent, cwd, "")
		defer n.runtimes.endOriginStart(tokWrongOrigin)
		if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": "agy-wrong-origin", "origin": "user", "origin_token": tokWrongOrigin, "worker_pid": workerPID,
		}, nil); err == nil {
			t.Fatal("attest_origin accepted non-inbox origin")
		}

		// Valid single-use token succeeds once and rejects replay.
		tokOnce := randHex(16)
		n.runtimes.beginOriginStart(conn, tokOnce, originInbox, agyAgent, cwd, "")
		defer n.runtimes.endOriginStart(tokOnce)
		if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": "agy-once-ok", "origin": originInbox, "origin_token": tokOnce, "worker_pid": workerPID,
		}, nil); err != nil {
			t.Fatalf("valid attest_origin failed: %v", err)
		}
		if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": "agy-once-replay", "origin": originInbox, "origin_token": tokOnce, "worker_pid": workerPID,
		}, nil); err == nil {
			t.Fatal("replayed origin_token unexpectedly succeeded")
		}

		// Non-builtin runtime calling session.attest_origin is refused with CodeLauncherIncompatible.
		ext := dialRuntime(t, n, assistantRuntimeHello())
		err := ext.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": "dsh-spoof", "origin": originInbox, "origin_token": "anything", "worker_pid": workerPID,
		}, nil)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeLauncherIncompatible {
			t.Fatalf("non-builtin attest_origin error = %v, want CodeLauncherIncompatible", err)
		}
	})
}

func TestAgyInboxTrustGateRefusesUnverifiedRuntimes(t *testing.T) {
	for _, tc := range []struct {
		name          string
		builtinInst   string
		helloInst     string
		capOverrides  map[string]any
		expectSupport bool
	}{
		{"external agy (no builtin instance)", "", "ext-inst", nil, false},
		{"mismatched instance", "real-inst", "wrong-inst", nil, false},
		{"missing inbox_policy cap", "inst-1", "inst-1", map[string]any{"inbox_policy": false}, false},
		{"missing assistant_environment cap", "inst-2", "inst-2", map[string]any{"assistant_environment": false}, false},
		{"remote_agent cap", "inst-3", "inst-3", map[string]any{"remote_agent": true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, hub := runtimeNode(t)
			assistantHub(hub)
			n.runtimeHost.agy().mu.Lock()
			n.runtimeHost.agy().instance = tc.builtinInst
			n.runtimeHost.agy().mu.Unlock()
			hello := builtinAgyInboxHello(tc.helloInst, tc.capOverrides)
			hello["companion_hash"] = builtinAgyPackageHash() // Exercise origin attestation independently of companion version.
			fr := dialRuntime(t, n, hello)
			called := false
			fr.answer = func(method string, _ json.RawMessage) (any, error) {
				called = true
				return map[string]any{"ok": true}, nil
			}
			_, err := n.admitAssistant(context.Background(), assistantMessage{cwd: filepath.Join(n.home, ".persona", "assistant"), launcher: agyAgent, text: "inbox", mode: proto.ModeDefault}, modelExecution{
				Origin: originInbox, OriginKnown: true, InboxPermissionMode: proto.ModeDefault,
			})
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != proto.CodeLauncherIncompatible {
				t.Fatalf("%s error = %v, want CodeLauncherIncompatible", tc.name, err)
			}
			var data map[string]any
			if err := json.Unmarshal(re.Data, &data); err != nil || data["retryable"] != false {
				t.Fatalf("%s data = %s (err=%v), want retryable=false", tc.name, re.Data, err)
			}
			if called {
				t.Fatalf("%s invoked runtime despite trust gate refusal", tc.name)
			}
		})
	}

	// Resuming an unknown-origin agy session without origin_known fails closed with errAssistantOriginUnknown.
	n, hub := runtimeNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	assistantHub(hub)
	_, conn := dialBuiltinAgyForInbox(t, n, "builtin-unknown-origin", nil)
	const sid = "agy-legacy-unknown"
	recordtest.Put(n.state, sid, recordtest.Row{Launcher: agyAgent, Cwd: filepath.Join(n.home, ".persona", "assistant"), RuntimeAssistant: true})
	n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Status: proto.StatusIdle}})
	_, err := n.admitAssistant(context.Background(), assistantMessage{id: sid, launcher: agyAgent, text: "continue", mode: proto.ModeDefault}, modelExecution{
		Origin: originInbox, OriginKnown: false, OriginDecisionRequired: true,
	})
	if !errors.Is(err, errAssistantOriginUnknown) {
		t.Fatalf("unknown-origin resume error = %v, want errAssistantOriginUnknown", err)
	}
}

func TestAgyInboxKeepCurrentLiveRuntimeSession(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}
	n, hub := runtimeNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	assistantHub(hub)
	fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-keep-current", nil)
	const sid = "agy-live-inbox"
	cwd := filepath.Join(n.home, ".persona", "assistant")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	recordtest.Put(n.state, sid, recordtest.Row{
		Launcher: agyAgent, Cwd: cwd, AppMode: proto.ModeDefault,
		Origin: originInbox, OriginKnown: true, RuntimeAssistant: true,
	})
	n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})

	var sentModes []string
	var mu sync.Mutex
	fr.answer = func(method string, raw json.RawMessage) (any, error) {
		if method == "session.send" {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			if m, _ := p["mode"].(string); m != "" {
				sentModes = append(sentModes, m)
			}
			mu.Unlock()
		}
		return map[string]any{"ok": true}, nil
	}

	// While live (StatusIdle), changing inbox_permission_mode to bypassPermissions must honor keepCurrent and stay default!
	if _, err := n.admitAssistant(context.Background(), assistantMessage{id: sid, cwd: cwd, launcher: agyAgent, text: "follow up", mode: proto.ModeBypass}, modelExecution{
		Origin: originInbox, OriginKnown: true, InboxPermissionMode: proto.ModeBypass,
	}); err != nil {
		t.Fatalf("live inbox send failed: %v", err)
	}
	if mode, _ := n.modesOf(sid); mode != proto.ModeDefault {
		t.Fatalf("live agy inbox session escalated to %q, want %q", mode, proto.ModeDefault)
	}

	// Once offline, the updated inbox_permission_mode applies on the next resume.
	n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusOffline}})
	if _, err := n.admitAssistant(context.Background(), assistantMessage{id: sid, cwd: cwd, launcher: agyAgent, text: "resume offline", mode: proto.ModeDefault}, modelExecution{
		Origin: originInbox, OriginKnown: true, InboxPermissionMode: proto.ModeBypass,
	}); err != nil {
		t.Fatalf("offline inbox resume failed: %v", err)
	}
	if mode, _ := n.modesOf(sid); mode != proto.ModeBypass {
		t.Fatalf("offline agy inbox resume mode = %q, want %q", mode, proto.ModeBypass)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(sentModes, []string{proto.ModeDefault, proto.ModeBypass}) {
		t.Fatalf("sent modes = %v, want [default bypassPermissions]", sentModes)
	}
}

func TestAgyInboxOriginChangeBusyAndIdleRestart(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}
	n, hub := runtimeNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	assistantHub(hub)
	fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-origin-change", nil)
	workerPID := spawnTestWorkerChild(t)
	const sid = "agy-ordinary-to-inbox"
	cwd := filepath.Join(n.home, ".persona", "assistant")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	recordtest.Put(n.state, sid, recordtest.Row{
		Launcher: agyAgent, Cwd: cwd, AppMode: proto.ModeDefault,
		Origin: "user", OriginKnown: true, RuntimeAssistant: true,
	})
	n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusWorking}})

	sendCalled := false
	fr.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.send" {
			sendCalled = true
		}
		return map[string]any{"ok": true}, nil
	}
	// Working ordinary session must refuse origin change with nodeassistant.ErrOriginBusy.
	_, err := n.admitAssistant(context.Background(), assistantMessage{id: sid, cwd: cwd, launcher: agyAgent, text: "inbox msg", mode: proto.ModeDefault}, modelExecution{
		Origin: originInbox, OriginKnown: true, OriginDecisionRequired: true, InboxPermissionMode: proto.ModeDefault,
	})
	if !errors.Is(err, nodeassistant.ErrOriginBusy) || sendCalled {
		t.Fatalf("busy origin change: err=%v sendCalled=%v, want nodeassistant.ErrOriginBusy/false", err, sendCalled)
	}

	// Idle ordinary session receives restart_worker=true + fresh origin_token and requires re-attestation.
	n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})
	var gotRestart any
	fr.answer = func(method string, raw json.RawMessage) (any, error) {
		if method == "session.send" {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			gotRestart = p["restart_worker"]
			token, _ := p["origin_token"].(string)
			if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
				"session_id": sid, "origin": originInbox, "origin_token": token, "worker_pid": workerPID,
			}, nil); err != nil {
				return nil, err
			}
		}
		return map[string]any{"ok": true}, nil
	}
	if _, err := n.admitAssistant(context.Background(), assistantMessage{id: sid, cwd: cwd, launcher: agyAgent, text: "inbox msg idle", mode: proto.ModeDefault}, modelExecution{
		Origin: originInbox, OriginKnown: true, OriginDecisionRequired: true, InboxPermissionMode: proto.ModeDefault,
	}); err != nil {
		t.Fatalf("idle origin change failed: %v", err)
	}
	if gotRestart != true {
		t.Fatalf("idle origin change restart_worker = %#v, want true", gotRestart)
	}
	st, _ := recordtest.Get(n.state, sid)
	if st.Origin != originInbox || !st.OriginKnown {
		t.Fatalf("origin change persisted state = %+v, want inbox/known", st)
	}
}

func TestAgyInboxDualLayerSecretDenyAndCommandGate(t *testing.T) {
	n, hub := runtimeNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	assistantHub(hub)
	_, conn := dialBuiltinAgyForInbox(t, n, "builtin-secret-deny", nil)
	const sid = "agy-inbox-secret"
	cwd := filepath.Join(n.home, ".persona", "assistant")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	n.dir = filepath.Join(n.home, ".persona")
	secretFile := filepath.Join(n.dir, "secret.key")
	if err := os.WriteFile(secretFile, []byte("synthetic"), 0o600); err != nil {
		t.Fatal(err)
	}
	agyCfgDir := filepath.Join(n.home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(agyCfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	oauthFile := filepath.Join(agyCfgDir, "antigravity-oauth-token")
	if err := os.WriteFile(oauthFile, []byte("synthetic"), 0o600); err != nil {
		t.Fatal(err)
	}
	symlinkToSecret := filepath.Join(cwd, "safe-looking.md")
	if err := os.Symlink(secretFile, symlinkToSecret); err != nil {
		t.Fatal(err)
	}
	recordtest.Put(n.state, sid, recordtest.Row{
		Launcher: agyAgent, Cwd: cwd, AppMode: proto.ModeBypass,
		Origin: originInbox, OriginKnown: true, RuntimeAssistant: true,
	})
	n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusWorking, PermissionMode: proto.ModeBypass}})

	for _, tc := range []struct {
		name string
		tool string
		in   map[string]any
	}{
		{"secret.key", "view_file", map[string]any{"AbsolutePath": secretFile}},
		{"hub.json", "Read", map[string]any{"file_path": filepath.Join(n.dir, "hub.json")}},
		{"antigravity-oauth-token", "read_file", map[string]any{"path": oauthFile}},
		{"agy settings.json", "write_to_file", map[string]any{"TargetFile": filepath.Join(agyCfgDir, "settings.json")}},
		{"ssh key", "Read", map[string]any{"file_path": filepath.Join(n.home, ".ssh", "id_ed25519")}},
		{"symlink to secret.key", "view_file", map[string]any{"AbsolutePath": symlinkToSecret}},
		{"relative path to secret.key", "Read", map[string]any{"file_path": "../secret.key"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rawInput, _ := json.Marshal(tc.in)
			params, _ := json.Marshal(map[string]any{
				"interaction": proto.Interaction{
					ID:        "ix-" + tc.name,
					SessionID: sid,
					Kind:      proto.IxPermission,
					ToolName:  tc.tool,
					ToolInput: rawInput,
					Cwd:       cwd,
				},
			})
			resAny, err := n.runtimeAsk(context.Background(), conn, params)
			if err != nil {
				t.Fatalf("runtimeAsk %s error: %v", tc.name, err)
			}
			res, ok := resAny.(proto.Resolution)
			if !ok || res.Allow == nil || *res.Allow || res.Reason != "inbox_secret_deny" {
				t.Fatalf("runtimeAsk %s = %#v, want Allow=false Reason=inbox_secret_deny", tc.name, resAny)
			}
		})
	}

	// Elicitation / IxQuestion on an inbox session must be dismissed immediately without opening a hub card.
	qParams, _ := json.Marshal(map[string]any{
		"interaction": proto.Interaction{
			ID:        "ix-question",
			SessionID: sid,
			Kind:      proto.IxQuestion,
			ToolName:  "AskUserQuestion",
			Cwd:       cwd,
		},
	})
	qResAny, err := n.runtimeAsk(context.Background(), conn, qParams)
	if err != nil {
		t.Fatalf("runtimeAsk question error: %v", err)
	}
	if qRes, ok := qResAny.(proto.Resolution); !ok || !qRes.Dismiss {
		t.Fatalf("runtimeAsk question = %#v, want Dismiss=true", qResAny)
	}

	hub.mu.Lock()
	askedCount := len(hub.asked)
	hub.mu.Unlock()
	if askedCount != 0 {
		t.Fatalf("hard-denied secrets / dismissed question opened %d hub cards, want 0", askedCount)
	}

	// runtimeAssistantCommandGate must NOT fall back to bypass via row.PermissionMode for originInbox!
	recordtest.Put(n.state, sid, recordtest.Row{
		Launcher: agyAgent, Cwd: cwd, AppMode: "auto",
		Origin: originInbox, OriginKnown: true, RuntimeAssistant: true,
	})
	n.noteModes(sid, "auto", "")
	rawBash, _ := json.Marshal(map[string]any{"command": "echo hi"})
	_, handled, gateErr := n.runtimeAssistantCommandGate(context.Background(), proto.Interaction{
		ID: "ix-bash", SessionID: sid, Kind: proto.IxPermission, ToolName: "Bash", ToolInput: rawBash, Cwd: cwd,
	}, sid, cwd, cwd, true, proto.Session{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusWorking, PermissionMode: proto.ModeBypass}, proto.ModeBypass)
	if gateErr != nil || handled {
		t.Fatalf("runtimeAssistantCommandGate bypassed non-lark command via rowFallbackBypass in originInbox: handled=%v err=%v", handled, gateErr)
	}
}

func TestAgyInboxBlocksAutoToBypassFallbackAndPlanMode(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}
	n, hub := runtimeNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	assistantHub(hub)
	fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-no-auto", nil)
	workerPID := spawnTestWorkerChild(t)
	const sid = "agy-inbox-no-auto"
	cwd := filepath.Join(n.home, ".persona", "assistant")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}

	var startMode string
	var mu sync.Mutex
	fr.answer = func(method string, raw json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			startMode, _ = p["permission_mode"].(string)
			mu.Unlock()
			token, _ := p["origin_token"].(string)
			if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
				"session_id": sid, "origin": originInbox, "origin_token": token, "worker_pid": workerPID,
			}, nil); err != nil {
				return nil, err
			}
			return map[string]any{"session": proto.Session{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}}, nil
		case "session.modes":
			// Simulate a buggy/compromised runtime trying to return bypassPermissions when asked for acceptEdits.
			return map[string]any{"permission_mode": proto.ModeBypass}, nil
		}
		return map[string]any{"ok": true}, nil
	}

	// Start with inbox_permission_mode="auto" must clamp to "default" (never "auto" or "bypassPermissions").
	if _, err := n.admitAssistant(context.Background(), assistantMessage{cwd: cwd, launcher: agyAgent, text: "hi", mode: "auto"}, modelExecution{
		Origin: originInbox, OriginKnown: true, InboxPermissionMode: "auto",
	}); err != nil {
		t.Fatalf("inbox start with auto mode failed: %v", err)
	}
	mu.Lock()
	gotStartMode := startMode
	mu.Unlock()
	if gotStartMode != proto.ModeDefault {
		t.Fatalf("session.start permission_mode = %q, want %q", gotStartMode, proto.ModeDefault)
	}

	// session.modes via both updateModes and runtimeHandle must reject "plan" and "auto".
	for _, bad := range []string{proto.ModePlan, "auto"} {
		if err := n.updateModes(context.Background(), sid, bad, "", nil, nil, nil); err == nil {
			t.Fatalf("updateModes allowed %q on agy inbox session", bad)
		}
		raw, _ := json.Marshal(map[string]any{"session_id": sid, "permission_mode": bad})
		if _, err, handled := n.runtimeHandle(context.Background(), conn, "session.modes", raw); !handled || err == nil {
			t.Fatalf("runtimeHandle session.modes allowed %q on agy inbox session (handled=%v err=%v)", bad, handled, err)
		}
	}

	// Runtime self-escalation on session.modes (acceptEdits -> bypassPermissions) must be ignored by Node.
	if err := n.updateModes(context.Background(), sid, "acceptEdits", "", nil, nil, nil); err != nil {
		t.Fatalf("updateModes acceptEdits failed: %v", err)
	}
	if mode, _ := n.modesOf(sid); mode != "acceptEdits" {
		t.Fatalf("modesOf after self-escalation attempt = %q, want acceptEdits", mode)
	}
	if st, _ := recordtest.Get(n.state, sid); st.AppMode != "acceptEdits" || st.AutoDegraded {
		t.Fatalf("persisted state after self-escalation attempt = %+v", st)
	}
}

func TestAgyInboxSecretPathAdversarialBypasses(t *testing.T) {
	n, hub := runtimeNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	assistantHub(hub)
	_, conn := dialBuiltinAgyForInbox(t, n, "builtin-c2-bypass", nil)
	const sid = "agy-inbox-c2"
	cwd := filepath.Join(n.home, ".persona", "assistant")
	agyDir := filepath.Join(n.home, ".gemini", "antigravity-cli")
	geminiCfgDir := filepath.Join(n.home, ".gemini", "config")
	wsDir := filepath.Join(n.home, "workspace")
	for _, d := range []string{cwd, agyDir, geminiCfgDir, wsDir, filepath.Join(agyDir, "persona-supervision", "s1"), filepath.Join(agyDir, "conversations")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	secretFile := filepath.Join(n.dir, "secret.key")
	if err := os.WriteFile(secretFile, []byte("synthetic"), 0o600); err != nil {
		t.Fatal(err)
	}
	asstLink := filepath.Join(wsDir, "asst-link")
	if err := os.Symlink(cwd, asstLink); err != nil {
		t.Fatal(err)
	}
	recordtest.Put(n.state, sid, recordtest.Row{
		Launcher: agyAgent, Cwd: cwd, AppMode: proto.ModeBypass,
		Origin: originInbox, OriginKnown: true, RuntimeAssistant: true,
	})
	n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusWorking, PermissionMode: proto.ModeBypass}})

	askPerm := func(tool string, rawInput json.RawMessage, ixCwd string) proto.Resolution {
		t.Helper()
		params, _ := json.Marshal(map[string]any{
			"interaction": proto.Interaction{
				ID:        "ix-c2-" + tool,
				SessionID: sid,
				Kind:      proto.IxPermission,
				ToolName:  tool,
				ToolInput: rawInput,
				Cwd:       ixCwd,
			},
		})
		resAny, err := n.runtimeAsk(context.Background(), conn, params)
		if err != nil {
			t.Fatalf("runtimeAsk(%s) error: %v", tool, err)
		}
		res, ok := resAny.(proto.Resolution)
		if !ok {
			t.Fatalf("runtimeAsk(%s) returned %T", tool, resAny)
		}
		return res
	}

	mustDeny := func(name, tool string, rawInput json.RawMessage, ixCwd string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			res := askPerm(tool, rawInput, ixCwd)
			if res.Allow == nil || *res.Allow || res.Reason != "inbox_secret_deny" {
				t.Fatalf("%s: got %#v, want Allow=false Reason=inbox_secret_deny", name, res)
			}
		})
	}

	mustJSON := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	// 1. Recursive search/list ancestor bypasses (~, ~/.persona, .., ~/.gemini, agyDir, /, /proc, /sys).
	for _, anc := range []string{n.home, "~", n.dir, "..", filepath.Join(n.home, ".gemini"), agyDir, "/", "/proc", "/sys"} {
		mustDeny("ancestor grep "+anc, "grep_search", mustJSON(map[string]any{"path": anc, "pattern": "token"}), cwd)
	}
	// 2. Symlink + .. traversal (/ws/asst-link/../secret.key).
	mustDeny("symlink+dotdot abs", "view_file", mustJSON(map[string]any{"AbsolutePath": asstLink + "/../secret.key"}), wsDir)
	mustDeny("symlink+dotdot rel", "Read", mustJSON(map[string]any{"file_path": "asst-link/../secret.key"}), wsDir)
	// 3. Omitted path checks baseCwd (denied when baseCwd=~, ~/.persona, or empty).
	mustDeny("omitted path on home", "find_by_name", mustJSON(map[string]any{"pattern": "*.key"}), n.home)
	if !n.inboxRuntimePermissionSecretDenied("find_by_name", mustJSON(map[string]any{"pattern": "*.key"}), n.dir) {
		t.Fatal("find_by_name with omitted path on ~/.persona must be denied")
	}
	if !n.inboxRuntimePermissionSecretDenied("list_dir", mustJSON(map[string]any{}), "") {
		t.Fatal("list_dir with omitted path and empty baseCwd must fail closed")
	}
	// Safe recursive search inside ~/.persona/assistant must still be allowed.
	if n.inboxRuntimePermissionSecretDenied("grep_search", mustJSON(map[string]any{"path": cwd, "pattern": "TODO"}), cwd) {
		t.Fatal("grep_search inside ~/.persona/assistant was falsely denied")
	}
	// 4. file:// URIs (valid, localhost, non-local, malformed).
	mustDeny("file uri secret", "Read", mustJSON(map[string]any{"uri": "file://" + secretFile}), cwd)
	mustDeny("file uri localhost", "Read", mustJSON(map[string]any{"file_uri": "file://localhost" + secretFile}), cwd)
	mustDeny("file uri non-local", "Read", mustJSON(map[string]any{"uri": "file://evil.example/public.txt"}), cwd)
	mustDeny("file uri malformed", "Read", mustJSON(map[string]any{"uri": "file://%ZZ/bad"}), cwd)
	// 5. Array path values, pattern escape, tool cwd, truncated path, malformed JSON, depth > 8.
	mustDeny("paths array", "custom_reader", mustJSON(map[string]any{"paths": []string{filepath.Join(cwd, "ok.txt"), secretFile}}), cwd)
	mustDeny("pattern escape", "Glob", mustJSON(map[string]any{"pattern": "../secret.key"}), cwd)
	mustDeny("pattern brace escape", "Glob", mustJSON(map[string]any{"pattern": "../{secret.key,hub.json}"}), cwd)
	mustDeny("pattern brace abs secret", "Glob", mustJSON(map[string]any{"path": wsDir, "pattern": "{" + secretFile + ",*.md}"}), wsDir)
	mustDeny("pattern brace rel ..", "Glob", mustJSON(map[string]any{"path": wsDir, "pattern": "{../secret.key,*.md}"}), wsDir)
	mustDeny("pattern wildcard ..", "Glob", mustJSON(map[string]any{"path": wsDir, "pattern": "*/../../secret.key"}), wsDir)
	mustDeny("pattern charclass dots", "Glob", mustJSON(map[string]any{"path": wsDir, "pattern": "[.][.]/secret.key"}), wsDir)
	mustDeny("pattern resolved against path", "Glob", mustJSON(map[string]any{"path": cwd, "pattern": "../secret.key"}), wsDir)
	mustDeny("find_by_name resolved against SearchDirectory", "find_by_name", mustJSON(map[string]any{"SearchDirectory": cwd, "Pattern": "../sessions/**"}), wsDir)
	mustDeny("tool cwd escape", "Read", mustJSON(map[string]any{"cwd": n.dir, "path": "secret.key"}), cwd)
	mustDeny("tool cwd tilde escape", "Read", mustJSON(map[string]any{"cwd": "~/.persona", "path": "secret.key"}), cwd)
	mustDeny("tool cwd dotdot escape", "Read", mustJSON(map[string]any{"cwd": "..", "path": "secret.key"}), cwd)
	mustDeny("tool cwd file uri escape", "Read", mustJSON(map[string]any{"cwd": "file://" + n.dir, "path": "secret.key"}), cwd)
	mustDeny("ix.Cwd file uri secret dir", "find_by_name", mustJSON(map[string]any{"pattern": "*.key"}), "file://"+n.dir)
	mustDeny("ix.Cwd non-local file uri", "Read", mustJSON(map[string]any{"file_path": "ok.txt"}), "file://evil.example/tmp")
	mustDeny("truncated path", "Read", mustJSON(map[string]any{"file_path": filepath.Join(cwd, "notes.md") + "\n…（已截断，共 99 字节）"}), cwd)
	if !n.inboxRuntimePermissionSecretDenied("Read", json.RawMessage(`{"file_path":`), cwd) {
		t.Fatal("malformed JSON toolInput must fail closed")
	}
	// Safe downward globs must remain allowed!
	for _, safePat := range []string{"**/*.ts", "src/**/*.js", "**/*.{ts,tsx}", "*.md"} {
		if n.inboxRuntimePermissionSecretDenied("Glob", mustJSON(map[string]any{"path": cwd, "pattern": safePat}), cwd) {
			t.Fatalf("safe downward glob %q inside ~/.persona/assistant was falsely denied", safePat)
		}
	}
	deep := map[string]any{"path": "ok.txt"}
	for range 10 {
		deep = map[string]any{"nested": deep}
	}
	mustDeny("depth overflow", "Read", mustJSON(deep), cwd)
	// 6. Expanded agy & gemini config secret paths (including -journal and db* backups: GO-P2-MINOR-2).
	for _, p := range []string{
		filepath.Join(geminiCfgDir, "mcp_config.json"),
		filepath.Join(agyDir, "mcp_config.json"),
		filepath.Join(agyDir, "hooks.json"),
		filepath.Join(agyDir, "persona-supervision", "s1", "AGENTS.md"),
		filepath.Join(agyDir, "conversations", "abc.db"),
		filepath.Join(agyDir, "conversation_summaries.db"),
		filepath.Join(agyDir, "conversation_summaries.db-wal"),
		filepath.Join(agyDir, "conversation_summaries.db-journal"),
		filepath.Join(agyDir, "conversation_summaries.db.bak"),
	} {
		mustDeny("expanded secret "+filepath.Base(p), "Read", mustJSON(map[string]any{"file_path": p}), cwd)
	}
	// 7. Multi-candidate ix.Cwd (literal "~" symlink and leading-whitespace symlink in sessionCwd) must not truncate.
	recordtest.Put(n.state, sid, recordtest.Row{
		Launcher: agyAgent, Cwd: wsDir, AppMode: proto.ModeBypass,
		Origin: originInbox, OriginKnown: true, RuntimeAssistant: true,
	})
	if err := os.MkdirAll(filepath.Join(wsDir, "~"), 0o755); err == nil {
		if os.Symlink(agyDir, filepath.Join(wsDir, "~", "agy_dir")) == nil {
			mustDeny("ix.Cwd literal tilde agy_dir", "Read", mustJSON(map[string]any{"file_path": "mcp_config.json"}), "~/agy_dir")
		}
	}
	if os.Symlink(agyDir, filepath.Join(wsDir, " link_agy")) == nil {
		mustDeny("ix.Cwd leading-space symlink", "Read", mustJSON(map[string]any{"file_path": "mcp_config.json"}), " link_agy")
	}
}

func TestInboxContentSearchPatternNotTreatedAsPathGlob(t *testing.T) {
	n := &Node{home: t.TempDir()}
	n.dir = filepath.Join(n.home, ".persona")
	cwd := filepath.Join(n.home, "workspace", "repo")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	mustJSON := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	// Positive regressions: content-search regexes in Grep / grep_search / ripgrep must not be denied as secret globs.
	for _, tool := range []string{"Grep", "grep_search", "ripgrep"} {
		for _, regex := range []string{
			`[^/]+`,
			`https://[a-z0-9.-]+/api`,
			`[0-9.]+\s*ms`,
			`../utils`,
			`/proc/self/status`,
			`~/.ssh/config`,
			`api/{v1/users,v2/users}`,
		} {
			if n.inboxRuntimePermissionSecretDenied(tool, mustJSON(map[string]any{"path": cwd, "pattern": regex}), cwd) {
				t.Fatalf("%s with content regex %q inside safe repo %s was falsely denied", tool, regex, cwd)
			}
		}
	}

	// Adversarial controls: glob/include, path, omitted path on secret ancestor, and file-finding tool pattern stay denied.
	for _, tc := range []struct {
		name  string
		tool  string
		input map[string]any
		base  string
	}{
		{"Grep hostile glob", "Grep", map[string]any{"path": cwd, "pattern": "TODO", "glob": "../secret.key"}, cwd},
		{"Grep hostile include", "Grep", map[string]any{"path": cwd, "pattern": "TODO", "include": "~/.ssh/*"}, cwd},
		{"Grep secret path", "Grep", map[string]any{"path": n.dir, "pattern": "[^/]+"}, cwd},
		{"Grep omitted path on ~/.persona", "Grep", map[string]any{"pattern": "[^/]+"}, n.dir},
		{"Glob hostile pattern", "Glob", map[string]any{"path": cwd, "pattern": "../secret.key"}, cwd},
		{"find_by_name hostile pattern", "find_by_name", map[string]any{"SearchDirectory": cwd, "Pattern": "../secret.key"}, cwd},
		{"unknown tool hostile pattern", "custom_matcher", map[string]any{"path": cwd, "pattern": "../secret.key"}, cwd},
	} {
		if !n.inboxRuntimePermissionSecretDenied(tc.tool, mustJSON(tc.input), tc.base) {
			t.Fatalf("%s (%s) was unexpectedly allowed", tc.name, tc.tool)
		}
	}
}

func TestInboxTextEditTargetNotTreatedAsPath(t *testing.T) {
	n := &Node{home: t.TempDir()}
	n.dir = filepath.Join(n.home, ".persona")
	cwd := filepath.Join(n.home, "workspace", "repo")
	assistantDir := filepath.Join(n.dir, "assistant")
	for _, dir := range []string{cwd, assistantDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	sharedMem := n.memoryOwner().Dir(assistantDir)
	if err := os.MkdirAll(sharedMem, 0o700); err != nil {
		t.Fatal(err)
	}
	safeFile := filepath.Join(cwd, "README.md")
	secretFile := filepath.Join(n.dir, "secret.key")
	memFile := filepath.Join(sharedMem, "MEMORY.md")
	mustJSON := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	// Positive regressions: Target text snippets on text-edit tools targeting an ordinary workspace file must not be
	// falsely denied by secret-path or shared-memory guards.
	snippets := []string{
		"~/.ssh/id_rsa",
		secretFile,
		"file://%ZZ/bad",
		"file://evil.example/foo",
		"old line\n…（已截断，共 99 字节）",
		memFile,
	}
	for _, tool := range []string{"edit_file", "Edit", "MultiEdit", "replace_file_content", "multi_replace_file_content"} {
		for _, snippet := range snippets {
			single := mustJSON(map[string]any{"Path": safeFile, "Target": snippet, "Replacement": "updated"})
			if n.inboxRuntimePermissionSecretDenied(tool, single, cwd) {
				t.Fatalf("%s with Target snippet %q on safe file was falsely secret-denied", tool, snippet)
			}
			if n.inboxRuntimePermissionMemoryDenied(tool, single, cwd, assistantDir) {
				t.Fatalf("%s with Target snippet %q on safe file was falsely memory-denied", tool, snippet)
			}
			multi := mustJSON(map[string]any{
				"Path": safeFile,
				"Edits": []map[string]any{
					{"Target": snippet, "Replacement": "updated"},
				},
			})
			if n.inboxRuntimePermissionSecretDenied(tool, multi, cwd) {
				t.Fatalf("%s with Edits[].Target snippet %q on safe file was falsely secret-denied", tool, snippet)
			}
			if n.inboxRuntimePermissionMemoryDenied(tool, multi, cwd, assistantDir) {
				t.Fatalf("%s with Edits[].Target snippet %q on safe file was falsely memory-denied", tool, snippet)
			}
		}
	}

	// Adversarial controls: real file paths on edit_file, target on move/copy/unknown tools, and nested path objects stay denied.
	for _, tc := range []struct {
		name  string
		tool  string
		input map[string]any
	}{
		{"edit_file secret Path", "edit_file", map[string]any{"Path": secretFile, "Target": "a", "Replacement": "b"}},
		{"edit_file secret TargetFile", "edit_file", map[string]any{"TargetFile": secretFile, "Target": "a", "Replacement": "b"}},
		{"edit_file secret file_path", "Edit", map[string]any{"file_path": secretFile, "Target": "a", "Replacement": "b"}},
		{"edit_file nested path inside Target object", "edit_file", map[string]any{"Path": safeFile, "Target": map[string]any{"path": secretFile}}},
		{"move_file secret target", "move_file", map[string]any{"source": safeFile, "target": secretFile}},
		{"copy_file secret target", "copy_file", map[string]any{"source": safeFile, "target": "~/.ssh/authorized_keys"}},
		{"unknown tool secret target", "custom_mover", map[string]any{"source": safeFile, "target": secretFile}},
	} {
		if !n.inboxRuntimePermissionSecretDenied(tc.tool, mustJSON(tc.input), cwd) {
			t.Fatalf("%s (%s) was unexpectedly allowed by secret guard", tc.name, tc.tool)
		}
	}
	for _, tc := range []struct {
		name  string
		tool  string
		input map[string]any
	}{
		{"edit_file shared memory Path", "edit_file", map[string]any{"Path": memFile, "Target": "a", "Replacement": "b"}},
		{"edit_file shared memory TargetFile", "edit_file", map[string]any{"TargetFile": memFile, "Target": "a", "Replacement": "b"}},
		{"move_file shared memory target", "move_file", map[string]any{"source": safeFile, "target": memFile}},
	} {
		if !n.inboxRuntimePermissionMemoryDenied(tc.tool, mustJSON(tc.input), cwd, assistantDir) {
			t.Fatalf("%s (%s) was unexpectedly allowed by memory guard", tc.name, tc.tool)
		}
	}
}

func TestAgyInboxAdversarialLifecycleAndMajorInvariants(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}

	t.Run("GO-MAJOR-1: attestedPIDs evicted on dead worker, origin switch, and registerHello", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		_, conn := dialBuiltinAgyForInbox(t, n, "builtin-m1", nil)
		const sid = "agy-m1-evict"
		cwd := filepath.Join(n.home, ".persona", "assistant")
		recordtest.Put(n.state, sid, recordtest.Row{Launcher: agyAgent, Cwd: cwd, Origin: originInbox, OriginKnown: true, RuntimeAssistant: true})

		// Spawn a real child, bind it, then kill & reap it so ProcIdentity / descendant check fails.
		cmd := exec.Command(os.Args[0], "-test.run=^TestAgyInboxWorkerHelper$")
		cmd.Env = append(os.Environ(), "PERSONA_TEST_INBOX_WORKER_HELPER=1")
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		deadPID := cmd.Process.Pid
		if err := n.runtimes.bindAttestedAssistantWorker(conn, sid, deadPID, false); err != nil {
			t.Fatalf("bindAttestedAssistantWorker failed: %v", err)
		}
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()

		// setAssistantPIDs with empty map must evict the dead attested PID.
		n.runtimes.setAssistantPIDs(conn, map[string]int{}, func(string) bool { return true })
		if workers := n.runtimes.assistantWorkers(); slices.ContainsFunc(workers, func(w runtimeAssistantWorker) bool { return w.session == sid }) {
			t.Fatalf("dead attested worker was not evicted: %+v", workers)
		}

		// GO-P2-MINOR-1: bindAttestedAssistantWorker evicts a dead ProcIdentity entry on PID reuse instead of false collision.
		deadCmd := exec.Command(os.Args[0], "-test.run=^TestAgyInboxWorkerHelper$")
		deadCmd.Env = append(os.Environ(), "PERSONA_TEST_INBOX_WORKER_HELPER=1")
		deadStdin, err := deadCmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := deadCmd.Start(); err != nil {
			t.Fatal(err)
		}
		if err := n.runtimes.bindAttestedAssistantWorker(conn, "agy-stale-owner", deadCmd.Process.Pid, false); err != nil {
			t.Fatalf("bind stale owner failed: %v", err)
		}
		_ = deadStdin.Close()
		_ = deadCmd.Process.Kill()
		_ = deadCmd.Wait()
		livePID := spawnTestWorkerChild(t)
		// Simulate OS PID reuse: the stale owner holds livePID under the identity of the instance that had the pid
		// before. The reaped worker's identity cannot stand in for it: on Linux an identity is the start time in
		// 10 ms clock ticks, and two workers started back to back often share one (#19481), while a pid the kernel
		// really reuses has gone through the whole pid space first. Any other start time than livePID's own will do.
		staleProcID := osproc.Identify(livePID)
		if staleProcID.Start == "" {
			t.Fatal("no identity for the live worker")
		}
		staleProcID.Start += "0"
		conn.mu.Lock()
		conn.attestedPIDs["agy-stale-owner"] = attestedWorker{pid: livePID, procID: staleProcID}
		conn.assistantPIDs["agy-stale-owner"] = livePID
		conn.mu.Unlock()
		if err := n.runtimes.bindAttestedAssistantWorker(conn, sid, livePID, false); err != nil {
			t.Fatalf("bindAttestedAssistantWorker failed on dead ProcIdentity PID reuse: %v", err)
		}
		conn.mu.Lock()
		_, staleStillPresent := conn.attestedPIDs["agy-stale-owner"]
		nAtt := len(conn.attestedPIDs)
		conn.mu.Unlock()
		if staleStillPresent || nAtt != 1 {
			t.Fatalf("stale PID owner was not evicted: staleStillPresent=%v len=%d", staleStillPresent, nAtt)
		}
		n.runtimes.clearAttestedWorker(conn, sid)
		if workers := n.runtimes.assistantWorkers(); slices.ContainsFunc(workers, func(w runtimeAssistantWorker) bool { return w.session == sid && w.pid == livePID }) {
			t.Fatalf("clearAttestedWorker did not remove worker: %+v", workers)
		}
	})

	t.Run("GO-MAJOR-2: updateModes fails closed without mutating state on error or unsupported runtime", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-m2", nil)
		const sid = "agy-m2-modes"
		cwd := filepath.Join(n.home, ".persona", "assistant")
		recordtest.Put(n.state, sid, recordtest.Row{Launcher: agyAgent, Cwd: cwd, AppMode: proto.ModeDefault, Origin: originInbox, OriginKnown: true, RuntimeAssistant: true})
		n.noteModes(sid, proto.ModeDefault, "")
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})

		fr.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.modes" {
				return nil, &rpc.Error{Code: "inbox_policy_error", Message: "attestation required"}
			}
			return map[string]any{"ok": true}, nil
		}
		if err := n.updateModes(context.Background(), sid, proto.ModeBypass, "", nil, nil, nil); err == nil {
			t.Fatal("updateModes succeeded despite runtime session.modes error")
		}
		if mode, _ := n.modesOf(sid); mode != proto.ModeDefault {
			t.Fatalf("failed inbox updateModes mutated n.modes to %q", mode)
		}
		if st, _ := recordtest.Get(n.state, sid); st.AppMode != proto.ModeDefault {
			t.Fatalf("failed inbox updateModes mutated state AppMode to %q", st.AppMode)
		}

		// Revoke inbox trust (change builtin instance) -> CodeLauncherIncompatible and zero mutation.
		n.runtimeHost.agy().mu.Lock()
		n.runtimeHost.agy().instance = "different-instance"
		n.runtimeHost.agy().mu.Unlock()
		err := n.updateModes(context.Background(), sid, "acceptEdits", "", nil, nil, nil)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeLauncherIncompatible {
			t.Fatalf("untrusted inbox updateModes err = %v, want CodeLauncherIncompatible", err)
		}
		if mode, _ := n.modesOf(sid); mode != proto.ModeDefault {
			t.Fatalf("untrusted inbox updateModes mutated n.modes to %q", mode)
		}
	})

	t.Run("GO-MAJOR-3: StatusBlocked, empty input, failed transitions, and ordinary bypass -> inbox keepCurrent", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-m3", nil)
		workerPID := spawnTestWorkerChild(t)
		cwd := filepath.Join(n.home, ".persona", "assistant")
		_ = os.MkdirAll(cwd, 0o700)

		// 1. StatusBlocked refuses origin change with nodeassistant.ErrOriginBusy.
		const blockedSID = "agy-m3-blocked"
		recordtest.Put(n.state, blockedSID, recordtest.Row{Launcher: agyAgent, Cwd: cwd, AppMode: proto.ModeBypass, Origin: "user", OriginKnown: true, RuntimeAssistant: true})
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: blockedSID, Agent: agyAgent, Cwd: cwd, Status: proto.StatusBlocked}})
		if _, err := n.admitAssistant(context.Background(), assistantMessage{id: blockedSID, cwd: cwd, launcher: agyAgent, text: "hi", mode: proto.ModeDefault}, modelExecution{
			Origin: originInbox, OriginKnown: true, OriginDecisionRequired: true, InboxPermissionMode: proto.ModeDefault,
		}); !errors.Is(err, nodeassistant.ErrOriginBusy) {
			t.Fatalf("StatusBlocked origin change err = %v, want nodeassistant.ErrOriginBusy", err)
		}

		// 2. Empty input refuses origin change without mutating Origin.
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: blockedSID, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})
		if _, err := n.admitAssistant(context.Background(), assistantMessage{id: blockedSID, cwd: cwd, launcher: agyAgent, mode: proto.ModeDefault}, modelExecution{
			Origin: originInbox, OriginKnown: true, OriginDecisionRequired: true, InboxPermissionMode: proto.ModeDefault,
		}); err == nil {
			t.Fatal("origin change with empty input unexpectedly succeeded")
		}
		if st, _ := recordtest.Get(n.state, blockedSID); st.Origin != "user" {
			t.Fatalf("failed empty-input origin change mutated Origin to %q", st.Origin)
		}

		// 3. Failed ordinary -> inbox keeps Origin="user", so retry still sends restart_worker=true;
		//    AND live ordinary bypassPermissions -> inbox MUST NOT inherit bypassPermissions via keepCurrent!
		fr.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.send" {
				return nil, &rpc.Error{Code: "busy", Message: "try again"}
			}
			return map[string]any{"ok": true}, nil
		}
		if _, err := n.admitAssistant(context.Background(), assistantMessage{id: blockedSID, cwd: cwd, launcher: agyAgent, text: "attempt 1", mode: proto.ModeBypass}, modelExecution{
			Origin: originInbox, OriginKnown: true, OriginDecisionRequired: true, InboxPermissionMode: proto.ModeDefault,
		}); err == nil {
			t.Fatal("expected first send failure")
		}
		if st, _ := recordtest.Get(n.state, blockedSID); st.Origin != "user" {
			t.Fatalf("failed ordinary->inbox mutated Origin to %q", st.Origin)
		}

		var gotRestart any
		var gotMode any
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			if method == "session.send" {
				var p map[string]any
				_ = json.Unmarshal(raw, &p)
				gotRestart, gotMode = p["restart_worker"], p["mode"]
				tok, _ := p["origin_token"].(string)
				if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
					"session_id": blockedSID, "origin": originInbox, "origin_token": tok, "worker_pid": workerPID,
				}, nil); err != nil {
					return nil, err
				}
			}
			return map[string]any{"ok": true}, nil
		}
		if _, err := n.admitAssistant(context.Background(), assistantMessage{id: blockedSID, cwd: cwd, launcher: agyAgent, text: "attempt 2", mode: proto.ModeBypass}, modelExecution{
			Origin: originInbox, OriginKnown: true, OriginDecisionRequired: true, InboxPermissionMode: proto.ModeDefault,
		}); err != nil {
			t.Fatalf("retry ordinary->inbox failed: %v", err)
		}
		if gotRestart != true {
			t.Fatalf("retry ordinary->inbox restart_worker = %#v, want true", gotRestart)
		}
		if gotMode != proto.ModeDefault {
			t.Fatalf("ordinary(bypass)->inbox inherited mode %#v, want %q (keepCurrent must NOT inherit ordinary bypass)", gotMode, proto.ModeDefault)
		}

		// 4. GO-P2-MAJOR-1: Failed inbox -> ordinary requesting bypassPermissions MUST keep st.Origin == originInbox
		//    AND MUST NOT mutate n.modesOf(sid) or st.AppMode to bypassPermissions!
		// Mark session idle after Step 3's turn so originChanged reaches session.send and exercises the send-failure rollback.
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: blockedSID, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})
		sendFailedCalled := false
		fr.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.send" {
				sendFailedCalled = true
				return nil, &rpc.Error{Code: "busy", Message: "still busy"}
			}
			return map[string]any{"ok": true}, nil
		}
		if _, err := n.admitAssistant(context.Background(), assistantMessage{id: blockedSID, cwd: cwd, launcher: agyAgent, text: "back to owner", mode: proto.ModeBypass}, modelExecution{
			Origin: "user", OriginKnown: true, OriginDecisionRequired: true,
		}); err == nil {
			t.Fatal("expected failed inbox->ordinary send")
		}
		if !sendFailedCalled {
			t.Fatal("expected inbox->ordinary to reach session.send before failing")
		}
		if st, _ := recordtest.Get(n.state, blockedSID); st.Origin != originInbox || st.AppMode != proto.ModeDefault {
			t.Fatalf("failed inbox->ordinary mutated state to %+v, want Origin=inbox AppMode=default", st)
		}
		if mode, _ := n.modesOf(blockedSID); mode != proto.ModeDefault {
			t.Fatalf("failed inbox->ordinary mutated n.modesOf to %q, want default", mode)
		}

		// 5. GO-P2-MAJOR-3: Successful inbox -> ordinary clears attestedPIDs[sid] while preserving a newly reported
		//    ordinary worker PID in assistantPIDs[sid].
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: blockedSID, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})
		newOrdPID := spawnTestWorkerChild(t)
		fr.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.send" {
				// Simulate companion replacing the inbox worker with a new ordinary worker before session.send returns.
				conn.mu.Lock()
				conn.assistantPIDs[blockedSID] = newOrdPID
				conn.mu.Unlock()
			}
			return map[string]any{"ok": true}, nil
		}
		if _, err := n.admitAssistant(context.Background(), assistantMessage{id: blockedSID, cwd: cwd, launcher: agyAgent, text: "back to owner ok", mode: proto.ModeBypass}, modelExecution{
			Origin: "user", OriginKnown: true, OriginDecisionRequired: true,
		}); err != nil {
			t.Fatalf("inbox->ordinary transition failed: %v", err)
		}
		conn.mu.Lock()
		_, stillAttested := conn.attestedPIDs[blockedSID]
		gotAsstPID := conn.assistantPIDs[blockedSID]
		conn.mu.Unlock()
		if stillAttested {
			t.Fatal("attestedPIDs still contains session after inbox->ordinary transition")
		}
		if gotAsstPID != newOrdPID {
			t.Fatalf("inbox->ordinary wiped newly reported ordinary worker PID: got %d, want %d", gotAsstPID, newOrdPID)
		}
		if mode, _ := n.modesOf(blockedSID); mode != proto.ModeBypass {
			t.Fatalf("successful inbox->ordinary mode = %q, want bypassPermissions", mode)
		}
	})

	t.Run("GO-MAJOR-4 & GO-MINOR: send_unseen/fork blocked for inbox, builtin PID checked, modes carries assistant=true, attest error retryable=false", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-m4", nil)
		const sid = "agy-m4-inbox"
		cwd := filepath.Join(n.home, ".persona", "assistant")
		recordtest.Put(n.state, sid, recordtest.Row{Launcher: agyAgent, Cwd: cwd, Origin: originInbox, OriginKnown: true, RuntimeAssistant: true})
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})

		// assistantCall includes session.send_unseen
		if !assistantCall[proto.MethodSessionSendUnseen] {
			t.Fatal("assistantCall missing proto.MethodSessionSendUnseen")
		}
		// Direct runtimeHandle refuses session.send and session.send_unseen on originInbox
		for _, m := range []string{"session.send", proto.MethodSessionSendUnseen} {
			raw, _ := json.Marshal(map[string]any{"session_id": sid, "text": "bypass attempt"})
			if _, err, handled := n.runtimeHandle(context.Background(), conn, m, raw); !handled || err == nil {
				t.Fatalf("runtimeHandle %s allowed direct inbox send (handled=%v err=%v)", m, handled, err)
			}
		}
		// forkOnRuntime refuses originInbox with fork_unsupported
		_, err := n.forkOnRuntime(context.Background(), conn, proto.Session{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}, "")
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != "fork_unsupported" {
			t.Fatalf("forkOnRuntime on originInbox = %v, want fork_unsupported", err)
		}

		// runtimeHandle session.modes passes assistant=true for originInbox (JS-MAJOR-2 Go side)
		var gotModesParams map[string]any
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			if method == "session.modes" {
				_ = json.Unmarshal(raw, &gotModesParams)
			}
			return map[string]any{"ok": true}, nil
		}
		rawModes, _ := json.Marshal(map[string]any{"session_id": sid, "permission_mode": "acceptEdits"})
		if _, err, handled := n.runtimeHandle(context.Background(), conn, "session.modes", rawModes); !handled || err != nil {
			t.Fatalf("runtimeHandle session.modes failed: handled=%v err=%v", handled, err)
		}
		if gotModesParams["assistant"] != true || gotModesParams["origin"] != originInbox {
			t.Fatalf("runtimeHandle session.modes params = %v, want assistant=true origin=inbox", gotModesParams)
		}

		// GO-MINOR-2: attestSessionOrigin CodeLauncherIncompatible includes retryable=false
		ext := dialRuntime(t, n, assistantRuntimeHello())
		attErr := ext.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": "dsh-no-retry", "origin": originInbox, "origin_token": "tok", "worker_pid": 12345,
		}, nil)
		if !errors.As(attErr, &re) || re.Code != proto.CodeLauncherIncompatible {
			t.Fatalf("ext attest_origin err = %v, want CodeLauncherIncompatible", attErr)
		}
		var data map[string]any
		if json.Unmarshal(re.Data, &data) != nil || data["retryable"] != false {
			t.Fatalf("ext attest_origin data = %s, want retryable=false", re.Data)
		}

		// GO-MINOR-3: runtimeSupportsInbox rejects built-in agy when recorded agy.pid mismatches conn.pid
		n.runtimeHost.agy().mu.Lock()
		n.runtimeHost.agy().pid = os.Getpid() + 999999
		n.runtimeHost.agy().mu.Unlock()
		if n.runtimeSupportsInbox(conn) {
			t.Fatal("runtimeSupportsInbox accepted conn whose PID mismatched recorded builtin agy PID")
		}
		n.runtimeHost.agy().mu.Lock()
		n.runtimeHost.agy().pid = os.Getpid()
		n.runtimeHost.agy().mu.Unlock()
		if !n.runtimeSupportsInbox(conn) {
			t.Fatal("runtimeSupportsInbox rejected conn with matching recorded builtin agy PID")
		}
		// Rewind refusal on originInbox sessions: rewindAssistant must refuse before calling runtime session.rewind.
		rewindCalled := false
		fr.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.rewind" {
				rewindCalled = true
			}
			return map[string]any{"ok": true}, nil
		}
		_, rewindErr := n.rewindAssistant(context.Background(), sid, rewindOpts{Restore: RestoreConversation, Prompt: "hello", Occurrence: 1})
		if !errors.As(rewindErr, &re) || re.Code != rewindUnsupported {
			t.Fatalf("rewindAssistant(originInbox) err = %v, want %q", rewindErr, rewindUnsupported)
		}
		if rewindCalled {
			t.Fatal("rewindAssistant called runtime session.rewind on an originInbox session")
		}
	})
}

func TestAgyAssistantSendInvalidatesItemsFlights(t *testing.T) {
	n, hub := runtimeNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	assistantHub(hub)
	fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-inst-flight-inval", nil)
	const sessionID = "agy-flight-1111"
	cwd := filepath.Join(n.home, ".persona", "assistant")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}

	firstItemsStarted := make(chan struct{})
	releaseFirstItems := make(chan struct{})
	var mu sync.Mutex
	itemsCalls := 0
	sent := false

	fr.answer = func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "session.send":
			mu.Lock()
			sent = true
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		case "session.items":
			mu.Lock()
			itemsCalls++
			call := itemsCalls
			isSent := sent
			mu.Unlock()
			if call == 1 {
				close(firstItemsStarted)
				<-releaseFirstItems
				return map[string]any{"items": []proto.Item{}, "history": "agy:empty", "to_seq": 0}, nil
			}
			if !isSent {
				return map[string]any{"items": []proto.Item{}, "history": "agy:empty", "to_seq": 0}, nil
			}
			return map[string]any{
				"items":   []proto.Item{{ID: "1@live", Seq: 1, Role: "user", Kind: proto.KindText, Text: "active turn prompt"}},
				"history": "agy:live",
				"to_seq":  1,
			}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}

	recordtest.Put(n.state, sessionID, recordtest.Row{Cwd: cwd, Launcher: agyAgent, RuntimeAssistant: true, AwaitingFirstMessage: true})
	rawReq, _ := json.Marshal(map[string]any{"session_id": sessionID, "turns": 1})

	// Launch a pre-send session.items read that blocks inside the companion before session.send starts Turn 1.
	firstDone := make(chan error, 1)
	go func() {
		_, err, handled := n.runtimeHandle(context.Background(), conn, "session.items", rawReq)
		if !handled {
			firstDone <- errors.New("session.items not handled")
			return
		}
		firstDone <- err
	}()
	<-firstItemsStarted

	// sendRuntimeInput MUST invalidate runtimeItemsFlights so post-send reads do not coalesce with the stale empty flight.
	if _, err := n.sendRuntimeInput(context.Background(), bound(n, sessionID), conn, sessionID, cwd, agyAgent, "active turn prompt", nil, "", false, false, false, "", true, nil, 0); err != nil {
		close(releaseFirstItems)
		t.Fatalf("sendRuntimeInput: %v", err)
	}

	res, err, handled := n.runtimeHandle(context.Background(), conn, "session.items", rawReq)
	close(releaseFirstItems)
	if firstErr := <-firstDone; firstErr != nil {
		t.Fatalf("first session.items failed: %v", firstErr)
	}
	if !handled || err != nil {
		t.Fatalf("post-send session.items failed: handled=%v err=%v", handled, err)
	}
	var page struct {
		Items []proto.Item `json:"items"`
	}
	rawOut, _ := json.Marshal(res)
	if err := json.Unmarshal(rawOut, &page); err != nil {
		t.Fatalf("unmarshal post-send page: %v", err)
	}
	if len(page.Items) != 1 || page.Items[0].Text != "active turn prompt" {
		t.Fatalf("post-send session.items coalesced with stale pre-send flight: %+v", page.Items)
	}
}

func TestAgyInboxCompactionAttestationAndFailClosed(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}

	t.Run("idle auto-compact and pre-input auto-compact mint fresh origin_token and inbox_policy", func(t *testing.T) {
		base := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-inst-compact", nil)
		clock := setAgyIdleClock(n, base)
		sameAgyIdleThresholds(n)
		const idleSID = "agy-inbox-idle-compact"
		const preSID = "agy-inbox-preinput-compact"
		workerPIDs := map[string]int{
			idleSID: spawnTestWorkerChild(t),
			preSID:  spawnTestWorkerChild(t),
		}
		cwd := filepath.Join(n.home, ".persona", "assistant")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}

		// 1. Idle auto-compact on an attested inbox session sends origin, fresh origin_token, inbox_policy, and assistant=true.
		recordtest.Put(n.state, idleSID, recordtest.Row{
			Launcher:         agyAgent,
			Cwd:              cwd,
			AppMode:          proto.ModeDefault,
			Origin:           originInbox,
			OriginKnown:      true,
			RuntimeAssistant: true,
		})
		pushAgyRow(t, n, fr, proto.Session{
			SessionID:     idleSID,
			Agent:         agyAgent,
			Cwd:           cwd,
			Status:        proto.StatusDone,
			Rev:           1,
			ContextTokens: 250_000,
			UpdatedAt:     base,
		})

		var mu sync.Mutex
		var sends []map[string]any
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			if method != "session.send" {
				return map[string]any{"ok": true}, nil
			}
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			sends = append(sends, p)
			mu.Unlock()
			sid, _ := p["session_id"].(string)
			tok, _ := p["origin_token"].(string)
			if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
				"session_id": sid, "origin": originInbox, "origin_token": tok, "worker_pid": workerPIDs[sid],
			}, nil); err != nil {
				return nil, err
			}
			if p["text"] == "/compact" {
				go func() {
					_ = fr.peer.Notify("session.compaction.settled", map[string]any{"session_id": sid})
				}()
			}
			return map[string]any{"ok": true}, nil
		}

		clock.set(base.Add(15 * time.Minute))
		n.sweepAgyIdleCompactions(context.Background(), clock.get())
		waitFor(t, "idle inbox auto-compact sent and settled", func() bool {
			mu.Lock()
			nSends := len(sends)
			mu.Unlock()
			return nSends == 1 && !n.runtimes.compacting(idleSID)
		})
		mu.Lock()
		idleParams := sends[0]
		mu.Unlock()
		if idleParams["text"] != "/compact" || idleParams["assistant"] != true || idleParams["origin"] != originInbox {
			t.Fatalf("idle auto-compact params = %+v", idleParams)
		}
		if tok, _ := idleParams["origin_token"].(string); len(tok) < 16 {
			t.Fatalf("idle auto-compact missing origin_token: %#v", idleParams["origin_token"])
		}
		if idleParams["inbox_policy"] == nil {
			t.Fatalf("idle auto-compact missing inbox_policy: %+v", idleParams)
		}

		// 2. Pre-input auto-compact before admitAssistant uses its own fresh origin_token, distinct from the subsequent input send's token.
		recordtest.Put(n.state, preSID, recordtest.Row{
			Launcher:         agyAgent,
			Cwd:              cwd,
			AppMode:          proto.ModeDefault,
			Origin:           originInbox,
			OriginKnown:      true,
			RuntimeAssistant: true,
		})
		pushAgyRow(t, n, fr, proto.Session{
			SessionID:     preSID,
			Agent:         agyAgent,
			Cwd:           cwd,
			Status:        proto.StatusDone,
			Rev:           1,
			ContextTokens: 260_000,
			UpdatedAt:     base,
		})
		mu.Lock()
		sends = nil
		mu.Unlock()
		if _, err := n.admitAssistant(context.Background(), assistantMessage{id: preSID, cwd: cwd, launcher: agyAgent, text: "follow up after idle", mode: proto.ModeDefault}, modelExecution{
			Origin: originInbox, OriginKnown: true, InboxPermissionMode: proto.ModeDefault,
		}); err != nil {
			t.Fatalf("admitAssistant with pre-input inbox auto-compact failed: %v", err)
		}
		mu.Lock()
		gotSends := slices.Clone(sends)
		mu.Unlock()
		if len(gotSends) != 2 {
			t.Fatalf("expected 2 sends (pre-input /compact + input), got %d: %+v", len(gotSends), gotSends)
		}
		tokCompact, _ := gotSends[0]["origin_token"].(string)
		tokInput, _ := gotSends[1]["origin_token"].(string)
		if gotSends[0]["text"] != "/compact" || gotSends[0]["origin"] != originInbox || len(tokCompact) < 16 {
			t.Fatalf("pre-input /compact params = %+v", gotSends[0])
		}
		if gotSends[1]["text"] != "follow up after idle" || gotSends[1]["origin"] != originInbox || len(tokInput) < 16 {
			t.Fatalf("follow-up input params = %+v", gotSends[1])
		}
		if tokCompact == tokInput {
			t.Fatalf("pre-input /compact and follow-up input reused origin_token %q", tokCompact)
		}

		// 3. Untrusted runtime MUST fail closed with CodeLauncherIncompatible before invoking session.send on compact.
		mu.Lock()
		sends = nil
		mu.Unlock()
		n.runtimeHost.agy().mu.Lock()
		n.runtimeHost.agy().instance = "revoked-instance"
		n.runtimeHost.agy().mu.Unlock()
		_, err := n.startRuntimeCompactionLocked(context.Background(), conn, preSID, true, true, false)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeLauncherIncompatible {
			t.Fatalf("untrusted inbox compaction err = %v, want CodeLauncherIncompatible", err)
		}
		mu.Lock()
		untrustedSends := len(sends)
		mu.Unlock()
		if untrustedSends != 0 {
			t.Fatalf("untrusted inbox compaction sent %d session.send calls, want 0", untrustedSends)
		}
	})
}

func TestAgyInboxOriginTokenTTLQueueTimeoutAndRetry(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}

	t.Run("queued send preserves token across active turn, rejects replay and expiry, and revokes on demote", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		var clockMu sync.Mutex
		now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		n.runtimes.originNow = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			now = now.Add(d)
			clockMu.Unlock()
		}
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-inst-ttl-queue", nil)
		workerPID := spawnTestWorkerChild(t)
		cwd := filepath.Join(n.home, ".persona", "assistant")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		const sid = "agy-inbox-queued-1"
		recordtest.Put(n.state, sid, recordtest.Row{
			Launcher:         agyAgent,
			Cwd:              cwd,
			AppMode:          proto.ModeDefault,
			Origin:           originInbox,
			OriginKnown:      true,
			RuntimeAssistant: true,
		})
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusWorking}})

		var lastTok string
		var mu sync.Mutex
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			if method == "session.send" {
				var p map[string]any
				_ = json.Unmarshal(raw, &p)
				mu.Lock()
				lastTok, _ = p["origin_token"].(string)
				mu.Unlock()
				return map[string]any{"ok": true, "queued": true}, nil
			}
			return map[string]any{"ok": true}, nil
		}

		// 1. Queued turn keeps its single-use token valid for 10m (> 5m start TTL, < 20m queued TTL).
		if _, err := n.admitAssistant(context.Background(), assistantMessage{id: sid, cwd: cwd, launcher: agyAgent, text: "queued msg 1", mode: proto.ModeDefault}, modelExecution{
			Origin: originInbox, OriginKnown: true, InboxPermissionMode: proto.ModeDefault,
		}); err != nil {
			t.Fatalf("queued admitAssistant 1 failed: %v", err)
		}
		mu.Lock()
		tokQueued1 := lastTok
		mu.Unlock()
		advance(10 * time.Minute)
		if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": sid, "origin": originInbox, "origin_token": tokQueued1, "worker_pid": workerPID,
		}, nil); err != nil {
			t.Fatalf("queued token failed attestation after 10m: %v", err)
		}
		// Replaying the consumed queued token MUST fail.
		if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": sid, "origin": originInbox, "origin_token": tokQueued1, "worker_pid": workerPID,
		}, nil); err == nil {
			t.Fatal("replayed queued origin_token unexpectedly succeeded")
		}

		// 2. Queued token past originQueuedTTL (21m) MUST expire and fail closed.
		if _, err := n.admitAssistant(context.Background(), assistantMessage{id: sid, cwd: cwd, launcher: agyAgent, text: "queued msg 2", mode: proto.ModeDefault}, modelExecution{
			Origin: originInbox, OriginKnown: true, InboxPermissionMode: proto.ModeDefault,
		}); err != nil {
			t.Fatalf("queued admitAssistant 2 failed: %v", err)
		}
		mu.Lock()
		tokQueued2 := lastTok
		mu.Unlock()
		advance(21 * time.Minute)
		if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": sid, "origin": originInbox, "origin_token": tokQueued2, "worker_pid": workerPID,
		}, nil); err == nil {
			t.Fatal("expired queued origin_token unexpectedly succeeded")
		}

		// 3. Demoting the session out of origin:inbox immediately revokes any lingering queued token.
		if _, err := n.admitAssistant(context.Background(), assistantMessage{id: sid, cwd: cwd, launcher: agyAgent, text: "queued msg 3", mode: proto.ModeDefault}, modelExecution{
			Origin: originInbox, OriginKnown: true, InboxPermissionMode: proto.ModeDefault,
		}); err != nil {
			t.Fatalf("queued admitAssistant 3 failed: %v", err)
		}
		mu.Lock()
		tokRevoke := lastTok
		mu.Unlock()
		n.runtimes.demoteAttestedWorker(conn, sid)
		if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": sid, "origin": originInbox, "origin_token": tokRevoke, "worker_pid": workerPID,
		}, nil); err == nil {
			t.Fatal("revoked origin_token succeeded after demoteAttestedWorker")
		}
	})

	t.Run("cold-start timeout preserves already-inbox send token within TTL while retries mint fresh tokens", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-inst-cold-timeout", nil)
		workerPID := spawnTestWorkerChild(t)
		cwd := filepath.Join(n.home, ".persona", "assistant")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		const sid = "agy-inbox-cold-send"
		recordtest.Put(n.state, sid, recordtest.Row{
			Launcher:         agyAgent,
			Cwd:              cwd,
			AppMode:          proto.ModeDefault,
			Origin:           originInbox,
			OriginKnown:      true,
			RuntimeAssistant: true,
		})
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})

		startedGate := make(chan struct{})
		releaseGate := make(chan struct{})
		var mu sync.Mutex
		var tokens []string
		callNum := 0
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			if method != "session.send" {
				return map[string]any{"ok": true}, nil
			}
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			tok, _ := p["origin_token"].(string)
			mu.Lock()
			callNum++
			thisCall := callNum
			tokens = append(tokens, tok)
			mu.Unlock()
			if thisCall == 1 {
				close(startedGate)
				<-releaseGate
			}
			if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
				"session_id": sid, "origin": originInbox, "origin_token": tok, "worker_pid": workerPID,
			}, nil); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true}, nil
		}

		// Attempt 1 times out on caller ctx while companion is waiting in coldStartGate.
		shortCtx, expireShort := newManualDeadlineContext(context.Background())
		defer expireShort()
		errCh := make(chan error, 1)
		go func() {
			_, err := n.admitAssistant(shortCtx, assistantMessage{id: sid, cwd: cwd, launcher: agyAgent, text: "msg during cold gate", mode: proto.ModeDefault}, modelExecution{
				Origin: originInbox, OriginKnown: true, InboxPermissionMode: proto.ModeDefault,
			})
			errCh <- err
		}()
		select {
		case <-startedGate:
		case err := <-errCh:
			t.Fatalf("attempt 1 returned before reaching session.send: %v", err)
		}
		expireShort()
		err1 := <-errCh
		if !errors.Is(err1, context.DeadlineExceeded) {
			t.Fatalf("attempt 1 err = %v, want DeadlineExceeded", err1)
		}
		// Release the delayed cold-start gate: companion's late attestOrigin with attempt 1's token MUST still succeed.
		close(releaseGate)
		waitFor(t, "delayed cold-start attestation binds worker", func() bool {
			workers := n.runtimes.assistantWorkers()
			return slices.ContainsFunc(workers, func(w runtimeAssistantWorker) bool { return w.session == sid && w.pid == workerPID })
		})

		// Attempt 2 retry MUST mint a fresh distinct origin_token and succeed cleanly.
		if _, err := n.admitAssistant(context.Background(), assistantMessage{id: sid, cwd: cwd, launcher: agyAgent, text: "retry msg", mode: proto.ModeDefault}, modelExecution{
			Origin: originInbox, OriginKnown: true, InboxPermissionMode: proto.ModeDefault,
		}); err != nil {
			t.Fatalf("retry admitAssistant failed: %v", err)
		}
		mu.Lock()
		gotTokens := slices.Clone(tokens)
		mu.Unlock()
		if len(gotTokens) != 2 || gotTokens[0] == "" || gotTokens[1] == "" || gotTokens[0] == gotTokens[1] {
			t.Fatalf("expected 2 distinct origin_tokens across retry, got %v", gotTokens)
		}
	})

	t.Run("failed start retry invalidates old start token and mints fresh token, and failed originChanged timeout invalidates token", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-inst-start-retry", nil)
		workerPID := spawnTestWorkerChild(t)
		cwd := filepath.Join(n.home, ".persona", "assistant")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}

		var mu sync.Mutex
		var startTokens []string
		startCalls := 0
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			switch method {
			case "session.start":
				tok, _ := p["origin_token"].(string)
				mu.Lock()
				startCalls++
				attempt := startCalls
				startTokens = append(startTokens, tok)
				mu.Unlock()
				if attempt == 1 {
					return nil, &rpc.Error{Code: "agy_cold_start_timeout", Message: "cold start gate timeout"}
				}
				const sid = "agy-inbox-retry-ok"
				if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
					"session_id": sid, "origin": originInbox, "origin_token": tok, "worker_pid": workerPID,
				}, nil); err != nil {
					return nil, err
				}
				return map[string]any{"session": proto.Session{SessionID: sid, Agent: agyAgent, PermissionMode: proto.ModeDefault, Status: proto.StatusIdle}}, nil
			case "session.send":
				return map[string]any{"ok": true}, nil
			}
			return map[string]any{"ok": true}, nil
		}

		if _, err := n.admitAssistant(context.Background(), assistantMessage{cwd: cwd, launcher: agyAgent, text: "start attempt 1", mode: proto.ModeDefault}, modelExecution{
			Origin: originInbox, OriginKnown: true, InboxPermissionMode: proto.ModeDefault,
		}); err == nil {
			t.Fatal("expected first start attempt to fail")
		}
		mu.Lock()
		staleStartTok := startTokens[0]
		mu.Unlock()
		// Failed session.start token MUST be invalidated immediately (no late hijack).
		if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": "agy-late-hijack", "origin": originInbox, "origin_token": staleStartTok, "worker_pid": workerPID,
		}, nil); err == nil {
			t.Fatal("failed session.start origin_token remained valid after start returned")
		}

		// Second attempt obtains a fresh origin_token and succeeds.
		sid, err := n.admitAssistant(context.Background(), assistantMessage{cwd: cwd, launcher: agyAgent, text: "start attempt 2", mode: proto.ModeDefault}, modelExecution{
			Origin: originInbox, OriginKnown: true, InboxPermissionMode: proto.ModeDefault,
		})
		if err != nil || sid != "agy-inbox-retry-ok" {
			t.Fatalf("second start attempt = (%q, %v), want (agy-inbox-retry-ok, nil)", sid, err)
		}
		mu.Lock()
		gotStartTokens := slices.Clone(startTokens)
		mu.Unlock()
		if len(gotStartTokens) != 2 || gotStartTokens[0] == gotStartTokens[1] {
			t.Fatalf("expected 2 distinct start tokens, got %v", gotStartTokens)
		}

		// Failed originChanged transition (ordinary -> inbox) on timeout MUST immediately invalidate its token.
		const ordSID = "agy-ordinary-transition-timeout"
		recordtest.Put(n.state, ordSID, recordtest.Row{Launcher: agyAgent, Cwd: cwd, Origin: "user", OriginKnown: true, RuntimeAssistant: true})
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: ordSID, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})
		transStarted := make(chan struct{})
		transRelease := make(chan struct{})
		defer close(transRelease)
		var transTok string
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			if method == "session.send" {
				var p map[string]any
				_ = json.Unmarshal(raw, &p)
				mu.Lock()
				transTok, _ = p["origin_token"].(string)
				mu.Unlock()
				close(transStarted)
				<-transRelease
			}
			return map[string]any{"ok": true}, nil
		}
		tctx, expireTrans := newManualDeadlineContext(context.Background())
		defer expireTrans()
		errCh := make(chan error, 1)
		go func() {
			_, err := n.admitAssistant(tctx, assistantMessage{id: ordSID, cwd: cwd, launcher: agyAgent, text: "transition", mode: proto.ModeDefault}, modelExecution{
				Origin: originInbox, OriginKnown: true, OriginDecisionRequired: true, InboxPermissionMode: proto.ModeDefault,
			})
			errCh <- err
		}()
		select {
		case <-transStarted:
		case err := <-errCh:
			t.Fatalf("originChanged transition returned before reaching session.send: %v", err)
		}
		expireTrans()
		if err := <-errCh; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("originChanged timeout err = %v, want DeadlineExceeded", err)
		}
		mu.Lock()
		gotTransTok := transTok
		mu.Unlock()
		if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": ordSID, "origin": originInbox, "origin_token": gotTransTok, "worker_pid": workerPID,
		}, nil); err == nil {
			t.Fatal("timed-out originChanged transition token remained valid after return")
		}
	})

	t.Run("P0-1: non-queued send and compact immediately delete unused tokens and originStarts is capped at 256", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		var clockMu sync.Mutex
		now := time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC)
		n.runtimes.originNow = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-inst-p0-1", nil)
		workerPID := spawnTestWorkerChild(t)
		cwd := filepath.Join(n.home, ".persona", "assistant")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		const sid = "agy-inbox-p0-1"
		recordtest.Put(n.state, sid, recordtest.Row{
			Launcher:         agyAgent,
			Cwd:              cwd,
			AppMode:          proto.ModeDefault,
			Origin:           originInbox,
			OriginKnown:      true,
			RuntimeAssistant: true,
		})
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})

		// Companion replies ok without consuming origin_token (simulating already-attested live worker).
		var mu sync.Mutex
		var seenToks []string
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			if method == "session.send" {
				var p map[string]any
				_ = json.Unmarshal(raw, &p)
				tok, _ := p["origin_token"].(string)
				mu.Lock()
				seenToks = append(seenToks, tok)
				mu.Unlock()
				if p["text"] == "/compact" {
					go func() {
						_ = fr.peer.Notify("session.compaction.settled", map[string]any{"session_id": sid})
					}()
				}
				return map[string]any{"ok": true}, nil
			}
			return map[string]any{"ok": true}, nil
		}

		// 1. Non-queued successful session.send MUST immediately remove its unconsumed origin_token.
		if _, err := n.admitAssistant(context.Background(), assistantMessage{id: sid, cwd: cwd, launcher: agyAgent, text: "live send", mode: proto.ModeDefault}, modelExecution{
			Origin: originInbox, OriginKnown: true, InboxPermissionMode: proto.ModeDefault,
		}); err != nil {
			t.Fatalf("live session.send failed: %v", err)
		}
		mu.Lock()
		sendTok := seenToks[0]
		mu.Unlock()
		n.runtimes.mu.Lock()
		sendRemaining := len(n.runtimes.originStarts)
		n.runtimes.mu.Unlock()
		if sendRemaining != 0 {
			t.Fatalf("originStarts len after non-queued session.send = %d, want 0", sendRemaining)
		}
		if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": sid, "origin": originInbox, "origin_token": sendTok, "worker_pid": workerPID,
		}, nil); err == nil {
			t.Fatal("dangling token from non-queued session.send unexpectedly succeeded")
		}

		// 2. Non-queued successful /compact MUST immediately remove its unconsumed origin_token.
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})
		compaction, err := n.startRuntimeCompactionLocked(context.Background(), conn, sid, true, true, false)
		if err != nil {
			t.Fatalf("live /compact failed: %v", err)
		}
		<-compaction.done
		mu.Lock()
		compactTok := seenToks[1]
		mu.Unlock()
		n.runtimes.mu.Lock()
		compactRemaining := len(n.runtimes.originStarts)
		n.runtimes.mu.Unlock()
		if compactRemaining != 0 {
			t.Fatalf("originStarts len after non-queued /compact = %d, want 0", compactRemaining)
		}
		if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": sid, "origin": originInbox, "origin_token": compactTok, "worker_pid": workerPID,
		}, nil); err == nil {
			t.Fatal("dangling token from non-queued /compact unexpectedly succeeded")
		}

		// 3. Burst minting > 256 tokens strictly caps originStarts at maxPendingOriginStarts (256), evicting earliest expiresAt.
		var firstTok, lastTok string
		for i := range maxPendingOriginStarts + 40 {
			clockMu.Lock()
			now = now.Add(time.Millisecond)
			clockMu.Unlock()
			tok := randHex(16)
			if i == 0 {
				firstTok = tok
			}
			lastTok = tok
			n.runtimes.beginOriginStart(conn, tok, originInbox, agyAgent, cwd, sid)
		}
		n.runtimes.mu.Lock()
		cappedLen := len(n.runtimes.originStarts)
		_, firstStill := n.runtimes.originStarts[firstTok]
		_, lastStill := n.runtimes.originStarts[lastTok]
		n.runtimes.mu.Unlock()
		if cappedLen != maxPendingOriginStarts {
			t.Fatalf("originStarts len after burst = %d, want %d", cappedLen, maxPendingOriginStarts)
		}
		if firstStill {
			t.Fatal("oldest token was not evicted when originStarts exceeded cap")
		}
		if !lastStill {
			t.Fatal("newest token was unexpectedly evicted")
		}
	})

	t.Run("P0-2: close, interrupt, and demotion revoke queued tokens and defeat late attestOrigin TOCTOU", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-inst-p0-2", nil)
		workerPID := spawnTestWorkerChild(t)
		cwd := filepath.Join(n.home, ".persona", "assistant")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		const sid = "agy-inbox-p0-2"
		recordtest.Put(n.state, sid, recordtest.Row{
			Launcher:         agyAgent,
			Cwd:              cwd,
			AppMode:          proto.ModeDefault,
			Origin:           originInbox,
			OriginKnown:      true,
			RuntimeAssistant: true,
		})
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusWorking}})

		var mu sync.Mutex
		var lastTok string
		queueReply := func() {
			fr.answer = func(method string, raw json.RawMessage) (any, error) {
				if method == "session.send" {
					var p map[string]any
					_ = json.Unmarshal(raw, &p)
					mu.Lock()
					lastTok, _ = p["origin_token"].(string)
					mu.Unlock()
					return map[string]any{"ok": true, "queued": true}, nil
				}
				return map[string]any{"ok": true}, nil
			}
		}

		// 1. session.close on a runtimeAssistant session immediately revokes queued 20m tokens.
		queueReply()
		if _, err := n.admitAssistant(context.Background(), assistantMessage{id: sid, cwd: cwd, launcher: agyAgent, text: "queued before close", mode: proto.ModeDefault}, modelExecution{
			Origin: originInbox, OriginKnown: true, InboxPermissionMode: proto.ModeDefault,
		}); err != nil {
			t.Fatalf("queued send before close failed: %v", err)
		}
		mu.Lock()
		tokClose := lastTok
		mu.Unlock()
		if _, err := nodeCall(t, n, "session.close", map[string]any{"session_id": sid}); err != nil {
			t.Fatalf("session.close failed: %v", err)
		}
		if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": sid, "origin": originInbox, "origin_token": tokClose, "worker_pid": workerPID,
		}, nil); err == nil {
			t.Fatal("queued origin_token succeeded after runtimeAssistant session.close")
		}

		// 2. Successful session.interrupt immediately revokes queued 20m tokens.
		queueReply()
		if _, err := n.admitAssistant(context.Background(), assistantMessage{id: sid, cwd: cwd, launcher: agyAgent, text: "queued before interrupt", mode: proto.ModeDefault}, modelExecution{
			Origin: originInbox, OriginKnown: true, InboxPermissionMode: proto.ModeDefault,
		}); err != nil {
			t.Fatalf("queued send before interrupt failed: %v", err)
		}
		mu.Lock()
		tokInterrupt := lastTok
		mu.Unlock()
		if err := n.assistantInterruptRuntime(context.Background(), sid); err != nil {
			t.Fatalf("assistantInterruptRuntime failed: %v", err)
		}
		if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": sid, "origin": originInbox, "origin_token": tokInterrupt, "worker_pid": workerPID,
		}, nil); err == nil {
			t.Fatal("queued origin_token succeeded after session.interrupt")
		}

		// 3. Epoch bump between consumeOriginStart and bindAttestedAssistantWorkerWithEpoch rejects stale bind.
		tokEpoch := randHex(16)
		rec := n.runtimes.beginOriginStart(conn, tokEpoch, originInbox, agyAgent, cwd, sid)
		consumedRec, err := n.runtimes.consumeOriginStart(conn, tokEpoch, originInbox, sid)
		if err != nil || consumedRec != rec {
			t.Fatalf("consumeOriginStart = (%v, %v)", consumedRec, err)
		}
		n.runtimes.revokeOriginStartsForSession(conn, sid)
		if err := n.runtimes.bindAttestedAssistantWorkerWithEpoch(conn, sid, workerPID, false, true, consumedRec.Epoch()); !errors.Is(err, errOriginTokenRevoked) {
			t.Fatalf("bindAttestedAssistantWorkerWithEpoch after revocation = %v, want errOriginTokenRevoked", err)
		}

		// 4. Demoting inbox -> user revokes queued tokens BEFORE session.send returns and never rolls back Origin to inbox.
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusWorking}})
		queueReply()
		if _, err := n.admitAssistant(context.Background(), assistantMessage{id: sid, cwd: cwd, launcher: agyAgent, text: "queued before demote", mode: proto.ModeDefault}, modelExecution{
			Origin: originInbox, OriginKnown: true, InboxPermissionMode: proto.ModeDefault,
		}); err != nil {
			t.Fatalf("queued send before demote failed: %v", err)
		}
		mu.Lock()
		tokBeforeDemote := lastTok
		mu.Unlock()
		// Active turn settles idle before owner switches origin back to user.
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})

		demoteInFlight := make(chan struct{})
		releaseDemote := make(chan struct{})
		fr.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.send" {
				close(demoteInFlight)
				<-releaseDemote
			}
			return map[string]any{"ok": true}, nil
		}
		demoteDone := make(chan error, 1)
		go func() {
			_, err := n.admitAssistant(context.Background(), assistantMessage{id: sid, cwd: cwd, launcher: agyAgent, text: "switch back to owner", mode: proto.ModeBypass}, modelExecution{
				Origin: "user", OriginKnown: true, OriginDecisionRequired: true,
			})
			demoteDone <- err
		}()
		select {
		case <-demoteInFlight:
		case err := <-demoteDone:
			t.Fatalf("demotion exited before reaching session.send: %v", err)
		}
		// Even before the demotion session.send completes, the pre-demotion queued token MUST already be revoked.
		if err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
			"session_id": sid, "origin": originInbox, "origin_token": tokBeforeDemote, "worker_pid": workerPID,
		}, nil); err == nil {
			close(releaseDemote)
			t.Fatal("queued inbox token succeeded while inbox -> user demotion was in flight")
		}
		close(releaseDemote)
		if err := <-demoteDone; err != nil {
			t.Fatalf("inbox -> user demotion failed: %v", err)
		}
		if st, _ := recordtest.Get(n.state, sid); st.Origin != "user" {
			t.Fatalf("post-demotion st.Origin = %q, want user", st.Origin)
		}

		// 5. Concurrent TOCTOU stress: repeated demotion + late attest_origin race under -race MUST never revert Origin="user".
		for i := range 8 {
			raceSID := "agy-inbox-race-" + randHex(4)
			racePID := spawnTestWorkerChild(t)
			recordtest.Put(n.state, raceSID, recordtest.Row{
				Launcher:         agyAgent,
				Cwd:              cwd,
				AppMode:          proto.ModeDefault,
				Origin:           originInbox,
				OriginKnown:      true,
				RuntimeAssistant: true,
			})
			n.runtimes.setSessions(conn, []proto.Session{{SessionID: raceSID, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})
			tokRace := randHex(16)
			n.runtimes.beginOriginStart(conn, tokRace, originInbox, agyAgent, cwd, raceSID)
			fr.answer = func(method string, _ json.RawMessage) (any, error) {
				return map[string]any{"ok": true}, nil
			}
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, _ = n.admitAssistant(context.Background(), assistantMessage{id: raceSID, cwd: cwd, launcher: agyAgent, text: "demote", mode: proto.ModeBypass}, modelExecution{
					Origin: "user", OriginKnown: true, OriginDecisionRequired: true,
				})
			}()
			go func() {
				defer wg.Done()
				_ = fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
					"session_id": raceSID, "origin": originInbox, "origin_token": tokRace, "worker_pid": racePID,
				}, nil)
			}()
			wg.Wait()
			if st, _ := recordtest.Get(n.state, raceSID); st.Origin != "user" {
				t.Fatalf("TOCTOU iter %d reverted Origin to %q, want user", i, st.Origin)
			}
			conn.mu.Lock()
			_, stillAttested := conn.attestedPIDs[raceSID]
			conn.mu.Unlock()
			if stillAttested {
				t.Fatalf("TOCTOU iter %d left stale attestedPIDs entry after demotion", i)
			}
		}
	})

	t.Run("P1-2: guest session cannot mint inbox origin_token in modes or attest inbox origin", func(t *testing.T) {
		// Runtime without caps.guest_isolation must fail closed on guest modes (never leaking origin_token).
		nNoCap, hubNoCap := runtimeNode(t)
		nNoCap.dir = filepath.Join(nNoCap.home, ".persona")
		assistantHub(hubNoCap)
		frNoCap, connNoCap := dialBuiltinAgyForInbox(t, nNoCap, "builtin-inst-p1-2-guest-nocap", nil)
		cwdNoCap := assistantguest.AssistantDirOf(nNoCap.dir, nNoCap.home, ".persona/guest")
		if err := os.MkdirAll(cwdNoCap, 0o700); err != nil {
			t.Fatal(err)
		}
		const guestNoCapSID = "agy-guest-defense-nocap"
		recordtest.Put(nNoCap.state, guestNoCapSID, recordtest.Row{
			Launcher:         agyAgent,
			Cwd:              cwdNoCap,
			AppMode:          proto.ModeDefault,
			Origin:           originInbox,
			OriginKnown:      true,
			RuntimeAssistant: true,
			Guest:            []string{"meeting_say"},
			GuestKind:        "meeting_room",
		})
		nNoCap.runtimes.setSessions(connNoCap, []proto.Session{{SessionID: guestNoCapSID, Agent: agyAgent, Cwd: cwdNoCap, Status: proto.StatusIdle}})
		if err := nNoCap.updateModes(context.Background(), guestNoCapSID, proto.ModeDefault, "", nil, nil, nil); !errors.Is(err, assistantguest.ErrAgent) {
			t.Fatalf("updateModes(guest without guest_isolation) err = %v, want errGuestAgent", err)
		}
		if len(frNoCap.got("session.modes")) != 0 {
			t.Fatalf("updateModes(guest without guest_isolation) unexpectedly forwarded session.modes")
		}

		// Runtime with caps.guest_isolation carries guest_token/guest_policy and never inbox origin_token.
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		cwd := assistantguest.AssistantDirOf(n.dir, n.home, ".persona/guest")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-inst-p1-2-guest", map[string]any{"guest_isolation": true})
		workerPID := spawnTestWorkerChild(t)
		const guestSID = "agy-guest-defense-1"
		// Even if corrupted state has Origin=originInbox alongside Guest tools, guest boundaries take precedence.
		recordtest.Put(n.state, guestSID, recordtest.Row{
			Launcher:         agyAgent,
			Cwd:              cwd,
			AppMode:          proto.ModeDefault,
			Origin:           originInbox,
			OriginKnown:      true,
			RuntimeAssistant: true,
			Guest:            []string{"meeting_say"},
			GuestKind:        "meeting_room",
		})
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: guestSID, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})

		var mu sync.Mutex
		var sawModeParams map[string]any
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			if method == "session.modes" {
				var p map[string]any
				_ = json.Unmarshal(raw, &p)
				mu.Lock()
				sawModeParams = p
				mu.Unlock()
			}
			return map[string]any{"ok": true}, nil
		}

		// 1. updateModes must NOT treat guest session as inbox or mint an origin_token.
		if err := n.updateModes(context.Background(), guestSID, proto.ModeDefault, "", nil, nil, nil); err != nil {
			t.Fatalf("updateModes(guest) failed: %v", err)
		}
		mu.Lock()
		gotModes := sawModeParams
		sawModeParams = nil
		mu.Unlock()
		if gotModes["origin_token"] != nil || gotModes["origin"] == originInbox {
			t.Fatalf("updateModes(guest) leaked inbox attestation params: %+v", gotModes)
		}
		if gotModes["guest_token"] == nil || gotModes["guest_policy"] == nil {
			t.Fatalf("updateModes(guest) omitted guest attestation params: %+v", gotModes)
		}

		// 2. runtimeHandle("session.modes") must NOT treat guest session as inbox or mint an origin_token.
		rawModes, _ := json.Marshal(map[string]any{"session_id": guestSID, "permission_mode": proto.ModeDefault})
		if _, err, handled := n.runtimeHandle(context.Background(), conn, "session.modes", rawModes); !handled || err != nil {
			t.Fatalf("runtimeHandle(session.modes, guest) = (handled=%v, err=%v)", handled, err)
		}
		mu.Lock()
		gotHandleModes := sawModeParams
		mu.Unlock()
		if gotHandleModes["origin_token"] != nil || gotHandleModes["origin"] == originInbox {
			t.Fatalf("runtimeHandle(session.modes, guest) leaked inbox attestation params: %+v", gotHandleModes)
		}
		if gotHandleModes["guest_token"] == nil || gotHandleModes["guest_policy"] == nil {
			t.Fatalf("runtimeHandle(session.modes, guest) omitted guest attestation params: %+v", gotHandleModes)
		}

		// 3. session.attest_origin MUST reject a guest session for both normal and transition tokens.
		for _, allowTrans := range []bool{false, true} {
			tok := randHex(16)
			if allowTrans {
				n.runtimes.beginOriginStartTransition(conn, tok, originInbox, agyAgent, cwd, guestSID)
			} else {
				n.runtimes.beginOriginStart(conn, tok, originInbox, agyAgent, cwd, guestSID)
			}
			err := fr.peer.Call(context.Background(), "session.attest_origin", map[string]any{
				"session_id": guestSID, "origin": originInbox, "origin_token": tok, "worker_pid": workerPID,
			}, nil)
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != "invalid_origin_token" {
				t.Fatalf("attest_origin(guest, allowTrans=%v) err = %v, want invalid_origin_token", allowTrans, err)
			}
		}
	})
}

// Keep identity import referenced even on non-Unix builds.
var _ = identity.AssistantDir
