package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

const rawThread = "019a0000-2000-7000-8000-333333333309"

func TestMain(tests *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "runner" {
		if err := noderunner.Command(context.Background(), os.Args[2:], "fixture"); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(tests.Run())
}

func TestFakeCodexAppServer(t *testing.T) {
	if os.Getenv("PERSONA_FAKE_CODEX_THREAD") == "" {
		return
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("PERSONA_FAKE_CODEX_TRACE"), "process"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	codexapptest.Serve[struct{}](t, nil, func(file, thread, cwd string) {
		writeHeader(t, file, thread, cwd)
	}, func(home, thread string) (string, string) {
		matches, _ := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*-"+thread+".jsonl"))
		if len(matches) == 0 {
			return "", thread
		}
		return matches[0], thread
	})
	os.Exit(0)
}

type catalogHarness struct {
	t      *testing.T
	peer   *rpc.Peer
	home   string
	trace  string
	cwd    string
	mu     sync.Mutex
	digest string
	states map[string]json.RawMessage
}

func newCatalogHarness(t *testing.T, launch string, alternate bool) *catalogHarness {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture launcher")
	}
	home, err := os.MkdirTemp("/tmp", "codex-first-send-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	profile := home
	if alternate {
		profile = t.TempDir()
	}
	codexHome := filepath.Join(profile, ".codex")
	trace := t.TempDir()
	for name, value := range map[string]string{
		"PERSONA_AGENT": "", "PERSONA_ASSISTANT": "", "PERSONA_CURSOR_HOME": "", "PERSONA_CONFIG": "",
		"HERDR_SOCKET_PATH": filepath.Join(home, "herdr.sock"), "HERDR_SESSION": "", "CLAUDE_CONFIG_DIR": "",
		"XDG_CONFIG_HOME": filepath.Join(home, ".config"), "XDG_DATA_HOME": filepath.Join(home, ".local", "share"), "XDG_CACHE_HOME": filepath.Join(home, ".cache"),
		"HOME": home, "ZDOTDIR": home, "SHELL": "/bin/sh", "PATH": filepath.Join(home, "bin") + ":/usr/bin:/bin",
		"CODEX_HOME": codexHome, "PERSONA_HOME": "", "PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES": "1",
		"PERSONA_FAKE_CODEX_THREAD":  rawThread,
		"PERSONA_FAKE_CODEX_ADDRESS": filepath.Join(home, "address"), "PERSONA_FAKE_CODEX_TRACE": trace,
		"PERSONA_FAKE_CODEX_COMPLETE": "1", "PERSONA_FAKE_CODEX_LAZY": "1", "PERSONA_FAKE_CODEX_LOOKUP_HOME": "",
		"PERSONA_SKILLS_DIR": filepath.Join(home, "skills"), "PERSONA_PLUGIN_SKILLS_DIR": filepath.Join(home, "plugin-skills"),
	} {
		t.Setenv(name, value)
		if strings.HasPrefix(name, "PERSONA_") {
			_, legacy := compat.EnvNames(name)
			t.Setenv(legacy, value)
		}
	}
	harness := &catalogHarness{t: t, home: codexHome, trace: trace, cwd: identity.HealthDir(home), digest: launch, states: map[string]json.RawMessage{}}
	for _, directory := range []string{filepath.Join(home, "bin"), harness.cwd} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexec '" + strings.ReplaceAll(executable, "'", "'\\''") + "' -test.run='^TestFakeCodexAppServer$'\n"
	fakeexe.Write(t, filepath.Join(home, "bin", "codex"), script)
	native, err := node.New("fixture")
	if err != nil {
		t.Fatal(err)
	}
	connection, remote := net.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	nodeDone, hubDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(nodeDone)
		_ = native.Serve(ctx, connection, connection, nil)
	}()
	harness.peer = rpc.New("hub", remote)
	harness.peer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		harness.mu.Lock()
		defer harness.mu.Unlock()
		switch method {
		case "state.load":
			return map[string]any{"sessions": harness.states}, nil
		case "assistant.context":
			return map[string]any{"text": "snapshot"}, nil
		case "assistant.model":
			return nil, fmt.Errorf("unknown method %s", method)
		case "mcp.tools":
			return map[string]any{"catalog_digest": harness.digest, "tools": []proto.Tool{}}, nil
		default:
			return map[string]any{}, nil
		}
	}
	go func() {
		defer close(hubDone)
		_ = harness.peer.Serve(ctx, remote)
	}()
	t.Cleanup(func() {
		cancel()
		_ = remote.Close()
		_ = connection.Close()
		for _, done := range []chan struct{}{nodeDone, hubDone} {
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Error("fixture did not stop")
			}
		}
	})
	if err := harness.call("node.configure", map[string]any{"machine_id": "box", "manager_id": "assistant", "herdr_autostart": false, "herdr_autoinstall": false}, nil); err != nil {
		t.Fatal(err)
	}
	if err := harness.call("engine.use", map[string]any{"hosts": []string{}, "default": ""}, nil); err != nil {
		t.Fatal(err)
	}
	return harness
}

func (harness *catalogHarness) call(method string, params, out any) error {
	ctx, cancel := context.WithTimeout(harness.t.Context(), 30*time.Second)
	defer cancel()
	return harness.peer.Call(ctx, method, params, out)
}

func (harness *catalogHarness) setCatalog(digest string) {
	harness.mu.Lock()
	harness.digest = digest
	harness.mu.Unlock()
}

func (harness *catalogHarness) start() string {
	harness.t.Helper()
	var reply struct {
		SessionID string `json:"session_id"`
	}
	if err := harness.call("assistant.send", map[string]any{"cwd": harness.cwd, "launcher": "codex", "text": ""}, &reply); err != nil || reply.SessionID == "" {
		harness.t.Fatalf("empty start: %q, %v", reply.SessionID, err)
	}
	return reply.SessionID
}

func (harness *catalogHarness) send(id, text string) {
	harness.t.Helper()
	if err := harness.call("session.send", map[string]any{"session_id": id, "text": text}, nil); err != nil {
		harness.t.Fatalf("%s: %v", text, err)
	}
	waitFor(harness.t, func() bool {
		var reply struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if err := harness.call("sessions.list", nil, &reply); err != nil {
			return false
		}
		for _, session := range reply.Sessions {
			if session.SessionID == id {
				return session.Status == proto.StatusIdle || session.Status == proto.StatusDone
			}
		}
		return false
	})
	var frame struct {
		Params struct {
			ThreadID string `json:"threadId"`
		}
	}
	data, err := os.ReadFile(filepath.Join(harness.trace, "turn-start"))
	if err != nil || json.Unmarshal(data, &frame) != nil || frame.Params.ThreadID != rawThread || !strings.Contains(string(data), text) {
		harness.t.Fatalf("missing input or wrong native thread: %s, %v", data, err)
	}
}

func (harness *catalogHarness) count(method string) int {
	harness.t.Helper()
	data, err := os.ReadFile(filepath.Join(harness.trace, "methods"))
	if err != nil {
		harness.t.Fatal(err)
	}
	return strings.Count(string(data), method+"\n")
}

func (harness *catalogHarness) persist() {
	harness.t.Helper()
	file := filepath.Join(harness.home, "sessions", "2026", "12", "18", "rollout-2026-12-18T00-00-00-"+rawThread+".jsonl")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		harness.t.Fatal(err)
	}
	writeHeader(harness.t, file, rawThread, harness.cwd)
	harness.t.Setenv("PERSONA_FAKE_CODEX_LOOKUP_HOME", "1")
}

func writeHeader(t *testing.T, file, thread, cwd string) {
	t.Helper()
	header, err := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]any{"id": thread, "cwd": cwd, "originator": "persona"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, append(header, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, ready func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for !ready() {
		select {
		case <-ctx.Done():
			t.Fatal("fixture did not become idle")
		case <-ticker.C:
		}
	}
}

func TestCodexAssistantFirstTurnCatalogRefresh(t *testing.T) {
	for _, testcase := range []struct {
		name, launch         string
		alternate, persisted bool
	}{
		{"new owner", "starting", true, false},
		{"missing launch digest", "", false, false},
		{"already resumable", "starting", true, true},
	} {
		t.Run(testcase.name, func(t *testing.T) {
			harness := newCatalogHarness(t, testcase.launch, testcase.alternate)
			id := harness.start()
			if testcase.alternate == (id == rawThread) {
				t.Fatalf("unexpected scoped ID %q", id)
			}
			if testcase.persisted {
				harness.persist()
			}
			harness.setCatalog("registered")
			harness.send(id, "first message")
			if harness.count("turn/start") != 1 {
				t.Fatal("first message was not delivered exactly once")
			}
			wantResume := 1
			if !testcase.persisted {
				if harness.count("thread/resume") != 0 || harness.count("thread/start") != 1 {
					t.Fatal("replaced the only copy of the thread")
				}
				harness.persist()
				harness.send(id, "after the rollout")
			}
			if harness.count("thread/resume") != wantResume {
				t.Fatal("resumable thread did not refresh its original catalog")
			}
			harness.send(id, "unchanged catalog")
			if harness.count("thread/resume") != wantResume {
				t.Fatal("unchanged catalog restarted Codex")
			}
			harness.setCatalog("changed schema")
			harness.send(id, "new schema")
			if harness.count("thread/resume") != wantResume+1 || harness.count("thread/start") != 1 {
				t.Fatal("schema change did not resume the original thread")
			}
			wantTurns := 3
			if !testcase.persisted {
				wantTurns++
			}
			if harness.count("turn/start") != wantTurns {
				t.Fatal("a message was dropped or sent twice")
			}
			var frame struct {
				Params struct {
					ThreadID string `json:"threadId"`
				}
			}
			data, err := os.ReadFile(filepath.Join(harness.trace, "turn-start"))
			if err != nil || json.Unmarshal(data, &frame) != nil || frame.Params.ThreadID != rawThread {
				t.Fatalf("wrong native thread: %s, %v", data, err)
			}
		})
	}
}

func TestCodexAssistantPendingFirstTurnCannotResumeWithoutRollout(t *testing.T) {
	harness := newCatalogHarness(t, "starting", true)
	id := harness.start()
	data, err := os.ReadFile(filepath.Join(harness.trace, "process"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(data))
	if err != nil {
		t.Fatal(err)
	}
	process, err := os.FindProcess(pid)
	if err != nil || process.Kill() != nil {
		t.Fatalf("could not stop fixture: %v", err)
	}
	waitFor(t, func() bool {
		err = harness.call("session.send", map[string]any{"session_id": id, "text": "first message"}, nil)
		if err == nil {
			t.Fatal("unverified cold resume succeeded")
		}
		return strings.Contains(err.Error(), "cannot resolve the Codex assistant's raw thread ID")
	})
	if harness.count("initialize") != 1 || harness.count("thread/start") != 1 || harness.count("thread/resume") != 0 || harness.count("turn/start") != 0 {
		t.Fatal("unverified cold resume sent native traffic")
	}
}

func TestCodexSessionSendPropagatesEffort(t *testing.T) {
	harness := newCatalogHarness(t, "starting", false)
	var reply struct {
		SessionID string `json:"session_id"`
	}
	if err := harness.call("assistant.send", map[string]any{
		"cwd":               harness.cwd,
		"launcher":          "codex",
		"effort":            "low",
		"model_fingerprint": "fp-low",
		"proc_fingerprint":  "pfp-codex",
		"text":              "",
	}, &reply); err != nil || reply.SessionID == "" {
		t.Fatalf("start codex with low effort: id=%q err=%v", reply.SessionID, err)
	}
	id := reply.SessionID
	harness.persist()

	waitIdle := func() proto.Session {
		t.Helper()
		var got proto.Session
		waitFor(t, func() bool {
			var list struct {
				Sessions []proto.Session `json:"sessions"`
			}
			if err := harness.call("sessions.list", nil, &list); err != nil {
				return false
			}
			for _, sess := range list.Sessions {
				if sess.SessionID == id {
					got = sess
					return sess.Status == proto.StatusIdle || sess.Status == proto.StatusDone
				}
			}
			return false
		})
		return got
	}

	// Send via session.send with an updated effort and model_fingerprint (the inbox retry/resume path).
	if err := harness.call("session.send", map[string]any{
		"session_id":        id,
		"launcher":          "codex",
		"effort":            "high",
		"model_fingerprint": "fp-high",
		"proc_fingerprint":  "pfp-codex",
		"text":              "retry with high effort",
	}, nil); err != nil {
		t.Fatalf("session.send high effort: %v", err)
	}
	sess := waitIdle()
	var frame struct {
		Params struct {
			Effort string `json:"effort"`
		} `json:"params"`
	}
	data, err := os.ReadFile(filepath.Join(harness.trace, "turn-start"))
	if err != nil || json.Unmarshal(data, &frame) != nil || frame.Params.Effort != "high" {
		t.Fatalf("session.send did not deliver updated effort=high to turn/start: data=%s err=%v", data, err)
	}
	if sess.Effort != "high" {
		t.Fatalf("session.send did not persist updated effort on session row: got %q, want %q", sess.Effort, "high")
	}

	// Subsequent bare session.send must keep the persisted effort=high without oscillating.
	if err := harness.call("session.send", map[string]any{
		"session_id": id,
		"text":       "bare followup",
	}, nil); err != nil {
		t.Fatalf("bare followup session.send: %v", err)
	}
	waitIdle()
	data, err = os.ReadFile(filepath.Join(harness.trace, "turn-start"))
	if err != nil || json.Unmarshal(data, &frame) != nil || frame.Params.Effort != "high" {
		t.Fatalf("bare followup did not retain persisted effort=high: data=%s err=%v", data, err)
	}
}
