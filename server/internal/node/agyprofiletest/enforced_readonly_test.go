package agyprofiletest_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/writeboundary/ossandbox"
)

func startResidentAgyPeer(t *testing.T, onHubReq func(ctx context.Context, method string, params json.RawMessage) (any, error)) (*rpc.Peer, string, func()) {
	t.Helper()
	home := shortHome(t)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PERSONA_HOME", "")
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(home, "h.sock"))
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", filepath.Join(home, ".gemini", "antigravity-cli"))

	dataDir := filepath.Join(home, ".persona")
	cfg := node.LocalConfig{
		DataDir:     dataDir,
		AttachPath:  filepath.Join(home, "a.sock"),
		HookPath:    filepath.Join(home, "k.sock"),
		RuntimePath: filepath.Join(home, "r.sock"),
	}
	ctx, cancel := context.WithCancel(t.Context())
	transport, err := node.OpenResidentTransport(ctx, cfg)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	rh := node.NewRuntimeHost("test", cfg.DataDir, cfg.RuntimePath)
	c1, c2 := net.Pipe()
	extra := make(chan net.Conn, 1)
	extra <- c1
	doneAttach := make(chan struct{})
	go func() {
		defer close(doneAttach)
		_ = node.AttachWithTransport(ctx, func() (*node.Node, error) { return node.New("test") }, extra, rh, transport)
	}()

	hub := rpc.New("hub", c2)
	hub.OnRequest = func(reqCtx context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "assistant.lark", "state.load":
			return map[string]any{}, nil
		}
		if onHubReq != nil {
			return onHubReq(reqCtx, method, params)
		}
		return map[string]any{}, nil
	}
	doneHub := make(chan struct{})
	go func() {
		defer close(doneHub)
		_ = hub.Serve(ctx, c2)
	}()
	// Send an initial RPC so AttachWithTransport peeks and binds the Node to RuntimeHost.
	var listRes map[string]any
	if err := hub.Call(ctx, "launchers.list", map[string]any{}, &listRes); err != nil {
		cancel()
		_ = c1.Close()
		_ = c2.Close()
		transport.Close()
		t.Fatalf("initial launchers.list: %v", err)
	}
	cleanup := func() {
		cancel()
		_ = c1.Close()
		_ = c2.Close()
		transport.Close()
		<-doneAttach
		<-doneHub
	}
	return hub, cfg.RuntimePath, cleanup
}

type fakeAgyRuntime struct {
	conn   net.Conn
	peer   *rpc.Peer
	helloR map[string]any
	mu     sync.Mutex
	params map[string][]json.RawMessage
	answer func(method string, params json.RawMessage) (any, error)
}

func (f *fakeAgyRuntime) got(method string) []json.RawMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.params[method])
}

func dialFakeAgy(t *testing.T, sock string, caps map[string]any) *fakeAgyRuntime {
	t.Helper()
	var c net.Conn
	var err error
	deadline := time.Now().Add(3 * time.Second)
	tick := time.NewTicker(15 * time.Millisecond)
	defer tick.Stop()
	for {
		c, err = net.Dial("unix", sock)
		if err == nil || !time.Now().Before(deadline) {
			break
		}
		<-tick.C
	}
	if err != nil {
		t.Fatalf("dial %s: %v", sock, err)
	}
	f := &fakeAgyRuntime{conn: c, params: map[string][]json.RawMessage{}}
	f.peer = rpc.New("agy-fake", c)
	f.peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		f.mu.Lock()
		f.params[method] = append(f.params[method], params)
		ans := f.answer
		f.mu.Unlock()
		if ans != nil {
			return ans(method, params)
		}
		return map[string]any{"ok": true}, nil
	}
	go func() { _ = f.peer.Serve(t.Context(), c) }()
	t.Cleanup(func() { _ = c.Close() })

	mergedCaps := map[string]any{
		"start": true, "send": true, "interrupt": true, "assistant": true,
	}
	for k, v := range caps {
		mergedCaps[k] = v
	}
	hello := map[string]any{
		"runtime":  "agy",
		"name":     "Antigravity",
		"agent":    "agy",
		"launcher": "agy",
		"launchers": []map[string]any{{
			"name": "agy", "agent": "agy",
			"models": []map[string]any{{"id": "gemini-pro"}},
		}},
		"caps": mergedCaps,
	}
	var out map[string]any
	if err := f.peer.Call(t.Context(), "runtime.hello", hello, &out); err != nil {
		t.Fatalf("runtime.hello: %v", err)
	}
	f.helloR = out
	return f
}

func shortHome(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "pr-ro-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func hubCallRaw(t *testing.T, hub *rpc.Peer, method string, params any) (json.RawMessage, error) {
	t.Helper()
	var raw json.RawMessage
	err := hub.Call(t.Context(), method, params, &raw)
	return raw, err
}

func TestAgyEnforcedReadonlyNodeFlow(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("OS write sandbox requires darwin or linux")
	}

	t.Run("hello advertises enforce_readonly and non-workspace readonly_sandbox only for capable local agy", func(t *testing.T) {
		// Host-independent: the fake runtime never execs the sandbox, so pin support instead of skipping.
		defer ossandbox.SetSupportedForTest(func() bool { return true })()
		hub, sock, cleanup := startResidentAgyPeer(t, nil)
		defer cleanup()

		fr := dialFakeAgy(t, sock, map[string]any{"enforce_readonly": true})
		rawFeatures, _ := fr.helloR["features"].([]any)
		var features []string
		for _, f := range rawFeatures {
			if s, ok := f.(string); ok {
				features = append(features, s)
			}
		}
		if !slices.Contains(features, "enforce_readonly") {
			t.Fatalf("runtime.hello features = %v, want enforce_readonly", features)
		}
		rawSB, _ := fr.helloR["readonly_sandbox"].([]any)
		if len(rawSB) < 3 {
			t.Fatalf("runtime.hello readonly_sandbox = %#v, want env + sandbox prefix", fr.helloR["readonly_sandbox"])
		}
		foundTmp := false
		for _, v := range rawSB {
			if s, _ := v.(string); strings.HasPrefix(s, "TMPDIR=") && strings.Contains(s, "agy-readonly-tmp") {
				foundTmp = true
			}
		}
		if !foundTmp {
			t.Fatalf("readonly_sandbox missing out-of-workspace agy-readonly-tmp TMPDIR: %v", rawSB)
		}

		// Older companion without caps.enforce_readonly omits feature, sandbox, and launcher flag.
		hubOld, sockOld, cleanupOld := startResidentAgyPeer(t, nil)
		defer cleanupOld()
		frOld := dialFakeAgy(t, sockOld, map[string]any{"enforce_readonly": false})
		oldFeats, _ := frOld.helloR["features"].([]any)
		if slices.Contains(oldFeats, any("enforce_readonly")) {
			t.Fatalf("older companion got enforce_readonly feature: %v", oldFeats)
		}
		if frOld.helloR["readonly_sandbox"] != nil {
			t.Fatalf("older companion got readonly_sandbox: %#v", frOld.helloR["readonly_sandbox"])
		}
		rawLaunchers, err := hubCallRaw(t, hubOld, "launchers.list", map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		var listedOld struct{ Launchers []proto.Launcher }
		if err := json.Unmarshal(rawLaunchers, &listedOld); err != nil {
			t.Fatal(err)
		}
		for _, l := range listedOld.Launchers {
			if l.EnforceReadonly {
				t.Fatalf("older companion launcher unexpectedly advertised EnforceReadonly: %+v", l)
			}
		}

		// Remote companion omits enforce_readonly even when requested in caps.
		frRem := dialFakeAgy(t, sock, map[string]any{"remote_agent": true, "enforce_readonly": true})
		remFeats, _ := frRem.helloR["features"].([]any)
		if slices.Contains(remFeats, any("enforce_readonly")) {
			t.Fatalf("remote companion got enforce_readonly feature: %v", remFeats)
		}
		_ = hub
	})

	t.Run("session start, send, modes, fork, rewind and ask enforce readonly with zero phone cards", func(t *testing.T) {
		// Host-independent: the fake runtime never execs the sandbox, so pin support instead of skipping.
		defer ossandbox.SetSupportedForTest(func() bool { return true })()
		var askedMu sync.Mutex
		asked := 0
		hub, sock, cleanup := startResidentAgyPeer(t, func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			if strings.Contains(method, "interaction") || strings.Contains(method, "ask") {
				askedMu.Lock()
				asked++
				askedMu.Unlock()
			}
			return map[string]any{}, nil
		})
		defer cleanup()

		fr := dialFakeAgy(t, sock, map[string]any{
			"enforce_readonly": true, "modes": true, "model": true, "fork": true, "rewind": true,
		})
		work := t.TempDir()
		sid := "agy-11111111-2222-3333-4444-555555555555"
		forkSID := "agy-99999999-8888-7777-6666-555555555555"

		var sessionsMu sync.Mutex
		sessions := []proto.Session{}
		fr.answer = func(method string, params json.RawMessage) (any, error) {
			var p map[string]any
			_ = json.Unmarshal(params, &p)
			switch method {
			case "session.start":
				if p["enforce_readonly"] != true {
					return nil, errors.New("missing enforce_readonly")
				}
				if p["permission_mode"] != proto.ModeDefault {
					return nil, errors.New("expected default permission_mode on agy readonly start")
				}
				sb, _ := p["readonly_sandbox"].([]any)
				if len(sb) < 3 {
					return nil, errors.New("missing readonly_sandbox")
				}
				for _, arg := range sb {
					if s, ok := arg.(string); ok && strings.Contains(s, work) {
						return nil, errors.New("readonly_sandbox must never include workspace cwd")
					}
				}
				sess := proto.Session{
					SessionID: sid, Cwd: work, Status: proto.StatusIdle, Launcher: "agy",
					AgentLabel: "Antigravity", StartedByPersona: true,
				}
				sessionsMu.Lock()
				sessions = append(sessions, sess)
				sessionsMu.Unlock()
				_ = fr.peer.Notify("runtime.sessions", map[string]any{"sessions": sessions})
				return map[string]any{"session": sess}, nil
			case "session.fork":
				branch := proto.Session{
					SessionID: forkSID, Cwd: work, Status: proto.StatusIdle, Launcher: "agy",
					AgentLabel: "Antigravity", StartedByPersona: true,
				}
				sessionsMu.Lock()
				sessions = append(sessions, branch)
				sessionsMu.Unlock()
				_ = fr.peer.Notify("runtime.sessions", map[string]any{"sessions": sessions})
				return map[string]any{"session_id": forkSID, "session": branch}, nil
			}
			return map[string]any{"ok": true}, nil
		}

		// Capable agy start with enforce_readonly succeeds even when PermissionMode="plan".
		rawStart, err := hubCallRaw(t, hub, "session.start", map[string]any{
			"cwd": work, "launcher": "agy", "prompt": "inspect",
			"permission_mode": proto.ModePlan, "enforce_readonly": true, "host": proto.HostAgy,
		})
		if err != nil {
			t.Fatalf("enforced readonly session.start failed: %v", err)
		}
		var startRes struct{ Session proto.Session }
		if err := json.Unmarshal(rawStart, &startRes); err != nil {
			t.Fatal(err)
		}
		if startRes.Session.SessionID != sid {
			t.Fatalf("started=%+v, want sid=%s", startRes.Session, sid)
		}

		// Terminal host agy refuses enforce_readonly with readonly_unsupported.
		var ref *rpc.Error
		if _, err := hubCallRaw(t, hub, "session.start", map[string]any{
			"cwd": work, "launcher": "agy", "prompt": "inspect",
			"enforce_readonly": true, "host": proto.EngineHerdr,
		}); !errors.As(err, &ref) || ref.Code != "readonly_unsupported" {
			t.Fatalf("terminal host agy enforce_readonly = %v, want readonly_unsupported", err)
		}

		// session.send injects enforce_readonly + readonly_sandbox and forces default mode.
		if _, err := hubCallRaw(t, hub, "session.send", map[string]any{"session_id": sid, "text": "next"}); err != nil {
			t.Fatalf("session.send: %v", err)
		}
		sent := fr.got("session.send")
		var sendBody map[string]any
		_ = json.Unmarshal(sent[len(sent)-1], &sendBody)
		if sendBody["enforce_readonly"] != true || sendBody["mode"] != proto.ModeDefault || sendBody["readonly_sandbox"] == nil {
			t.Fatalf("session.send params = %v", sendBody)
		}

		// session.modes refuses permission mode escalation, allows model switch with enforce_readonly.
		_, err = hubCallRaw(t, hub, "session.modes", map[string]any{"session_id": sid, "permission_mode": proto.ModeBypass})
		if !errors.As(err, &ref) || ref.Code != proto.CodeModesUnsupported {
			t.Fatalf("session.modes permission escalation = %v, want %s", err, proto.CodeModesUnsupported)
		}
		if _, err := hubCallRaw(t, hub, "session.modes", map[string]any{"session_id": sid, "model": "gemini-pro"}); err != nil {
			t.Fatalf("session.modes model switch: %v", err)
		}

		// session.fork propagates DispatchReadonly and readonly_sandbox.
		if _, err := hubCallRaw(t, hub, "session.fork", map[string]any{"session_id": sid}); err != nil {
			t.Fatalf("session.fork: %v", err)
		}
		forkCalls := fr.got("session.fork")
		var forkBody map[string]any
		_ = json.Unmarshal(forkCalls[len(forkCalls)-1], &forkBody)
		if forkBody["enforce_readonly"] != true || forkBody["readonly_sandbox"] == nil {
			t.Fatalf("session.fork params = %v", forkBody)
		}

		// session.rewind propagates DispatchReadonly and readonly_sandbox.
		if _, err := hubCallRaw(t, hub, "session.rewind", map[string]any{"session_id": sid, "target_item_id": "item-1", "restore": "conversation"}); err != nil {
			t.Fatalf("session.rewind: %v", err)
		}
		rewindCalls := fr.got("session.rewind")
		var rewindBody map[string]any
		_ = json.Unmarshal(rewindCalls[len(rewindCalls)-1], &rewindBody)
		if rewindBody["enforce_readonly"] != true || rewindBody["readonly_sandbox"] == nil {
			t.Fatalf("session.rewind params = %v", rewindBody)
		}

		// interaction.create intercepts Bash & Plan BEFORE phone cards (0 cards sent to hub).
		ask := func(ix map[string]any) proto.Resolution {
			t.Helper()
			var res proto.Resolution
			if err := fr.peer.Call(t.Context(), "interaction.create", map[string]any{"interaction": ix}, &res); err != nil {
				t.Fatalf("interaction.create: %v", err)
			}
			return res
		}
		resRead := ask(map[string]any{
			"id": "ix-ro-git", "session_id": sid, "kind": proto.IxPermission,
			"tool_name": "Bash", "cwd": work, "tool_input": map[string]any{"command": "git status"},
		})
		if resRead.Allow == nil || !*resRead.Allow {
			t.Fatalf("readonly git status = %+v, want allow=true", resRead)
		}
		resDenyWrite := ask(map[string]any{
			"id": "ix-ro-write", "session_id": sid, "kind": proto.IxPermission,
			"tool_name": "Write", "cwd": work, "tool_input": map[string]any{"file_path": filepath.Join(work, "x.txt"), "content": "x"},
		})
		if resDenyWrite.Allow == nil || *resDenyWrite.Allow || resDenyWrite.Reason != "gate_rule" {
			t.Fatalf("readonly Write = %+v, want allow=false reason=gate_rule", resDenyWrite)
		}
		resDenyCred := ask(map[string]any{
			"id": "ix-ro-cred", "session_id": sid, "kind": proto.IxPermission,
			"tool_name": "Bash", "cwd": work, "tool_input": map[string]any{"command": "cat ~/.persona/hub.json"},
		})
		if resDenyCred.Allow == nil || *resDenyCred.Allow || resDenyCred.Reason != "gate_rule" {
			t.Fatalf("readonly credential read = %+v, want allow=false reason=gate_rule", resDenyCred)
		}
		resPlan := ask(map[string]any{
			"id": "ix-ro-plan", "session_id": sid, "kind": proto.IxPlan,
			"tool_name": "ExitPlanMode", "plan": "p",
		})
		if resPlan.Allow == nil || *resPlan.Allow || resPlan.Reason != "gate_rule" {
			t.Fatalf("readonly IxPlan = %+v, want allow=false reason=gate_rule", resPlan)
		}
		askedMu.Lock()
		gotAsked := asked
		askedMu.Unlock()
		if gotAsked != 0 {
			t.Fatalf("hub received %d cards for readonly dispatch, want 0", gotAsked)
		}
		_ = os.ErrNotExist
	})

	t.Run("old agy companion without enforce_readonly cap refuses enforce_readonly start", func(t *testing.T) {
		hub, sock, cleanup := startResidentAgyPeer(t, nil)
		defer cleanup()
		_ = dialFakeAgy(t, sock, map[string]any{"enforce_readonly": false})

		_, err := hubCallRaw(t, hub, "session.start", map[string]any{
			"cwd": t.TempDir(), "launcher": "agy", "prompt": "hi",
			"enforce_readonly": true, "host": proto.HostAgy,
		})
		var ref *rpc.Error
		if !errors.As(err, &ref) || ref.Code != "readonly_unsupported" {
			t.Fatalf("older agy companion enforce_readonly = %v, want readonly_unsupported", err)
		}
	})
}
