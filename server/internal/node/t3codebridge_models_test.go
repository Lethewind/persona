//go:build !node_shard || node_t3codebridge

package node

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The apps' New Agent on a computer whose engine is T3 Code, in a project with no default model (as one made with
// `t3 project` or the MCP tools is): the first message starts the thread with the provider of the launcher picked and
// a model T3 Code offers, where it used to fail with T3 Code's "Pass modelSelection: the project has no default model".
func TestT3CodeFirstMessageStartsWithAModelWhenTheProjectHasNone(t *testing.T) {
	f := newFakeT3Code(t)
	n := startT3CodeTitles(t, f)

	first := func(start map[string]any, text string) string {
		t.Helper()
		raw, err := nodeCall(t, n, "session.start", start)
		if err != nil {
			t.Fatalf("start %v: %v", start, err)
		}
		var started struct {
			Session proto.Session `json:"session"`
		}
		_ = json.Unmarshal(raw, &started)
		sid := started.Session.SessionID
		if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": sid, "text": text, "client_msg_id": text}); err != nil {
			t.Fatalf("the first message after start %v: %v", start, err)
		}
		return sid
	}
	// Codex picked, no model: Codex's first model.
	sid := first(map[string]any{"cwd": "/code/demo/src", "launcher": "codex"}, "hello 测试")
	waitFor(t, "the thread's provider and model on its session", func() bool {
		s := listed(t, n)[sid]
		return s.Agent == "codex" && s.Model == "gpt-5"
	})
	// Claude and one of its models picked.
	first(map[string]any{"cwd": "/code/demo", "launcher": "claude", "model": "claude-opus"}, "hi claude")
	// A launcher whose name says nothing, of the kind the hub said (agent_type, passed on by the node).
	first(map[string]any{"cwd": "/code/demo", "launcher": "work", "agent_type": "codex"}, "hi work")

	f.mu.Lock()
	defer f.mu.Unlock()
	want := []string{"proj-1 codex/gpt-5", "proj-1 claudeAgent/claude-opus", "proj-1 codex/gpt-5"}
	if !slices.Equal(f.startModels, want) {
		t.Errorf("started with %q, want %q", f.startModels, want)
	}
	if wantStarts := []string{"proj-1 hello 测试", "proj-1 hi claude", "proj-1 hi work"}; !slices.Equal(f.starts, wantStarts) {
		t.Errorf("starts = %q, want %q", f.starts, wantStarts)
	}
}

// t3codeTestBridge is a bridge on f's MCP endpoint that has listed f's projects, as its first refresh does.
func t3codeTestBridge(t *testing.T, f *fakeT3Code) *t3codeBridge {
	t.Helper()
	m := newT3CodeMCP(f.srv.URL+"/mcp", f.token)
	if err := m.InitializeForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	b := newT3CodeBridge(m, nil, t.Logf)
	if st, ok := t3codeServerOf(t3codeHome()); ok {
		b.SetSettingsForTest(st.Settings()) // as runT3CodeBridge
	}
	b.SetNamesAtLaunchForTest(m.ToolTakesForTest(context.Background(), "t3_thread_launch", "generateTitle")) // as run
	projects, err := b.ListProjectsForTest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	b.SetProjectsForTest(projects)
	return b
}

// Which provider and model a new thread runs with (t3codebridge_models.go): the launcher's provider, the model picked
// when it offers it, else the project's default model on that provider, else the first model T3 Code lists for it.
func TestT3CodeModelRules(t *testing.T) {
	cases := []struct {
		name                    string
		defaults                map[string]any // f.defaults; nil: proj-2's codex/gpt-5-mini
		cwd, launcher, kind, mo string
		want                    string // "<project> <instance>/<model>"
	}{
		{"nothing picked, no project default: Codex, its first model", nil, "/code/demo", "", "", "", "proj-1 codex/gpt-5"},
		{"Codex, no model", nil, "/code/demo", "codex", "", "", "proj-1 codex/gpt-5"},
		{"Codex and a model of its", nil, "/code/demo", "codex", "", "gpt-5-mini", "proj-1 codex/gpt-5-mini"},
		{"Claude, no model", nil, "/code/demo", "claude", "", "", "proj-1 claudeAgent/claude-sonnet"},
		{"Claude and a model left out of the short list", nil, "/code/demo", "claude", "", "claude-haiku", "proj-1 claudeAgent/claude-haiku"},
		{"Claude and a model it does not offer: its first", nil, "/code/demo", "claude", "", "gpt-5", "proj-1 claudeAgent/claude-sonnet"},
		{"a provider instance of the launcher's name", nil, "/code/demo", "claude-relay", "", "", "proj-1 claude-relay/claude-opus"},
		{"a launcher of the kind the hub said", nil, "/code/demo", "cc", "claude", "", "proj-1 claudeAgent/claude-sonnet"},
		{"nothing picked, a project default: T3 Code's own", nil, "/code/demo/docs", "", "", "", "proj-2 codex/gpt-5-mini"},
		{"the project default on the launcher's provider", nil, "/code/demo/docs", "codex", "", "", "proj-2 codex/gpt-5-mini"},
		{"a project default on another provider", nil, "/code/demo/docs", "claude", "", "", "proj-2 claudeAgent/claude-sonnet"},
		{"a model with no launcher: the project default's provider", nil, "/code/demo/docs", "", "", "gpt-5", "proj-2 codex/gpt-5"},
		{"the project default's instance among the launcher's kind", map[string]any{
			"proj-1": map[string]any{"instanceId": "claude-relay", "model": "claude-opus"}},
			"/code/demo", "claude", "", "", "proj-1 claude-relay/claude-opus"},
		{"a project default in the older form (provider)", map[string]any{
			"proj-1": map[string]any{"provider": "codex", "model": "gpt-5-mini"}},
			"/code/demo", "codex", "", "", "proj-1 codex/gpt-5-mini"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeT3Code(t)
			useFakeT3Code(t, f)
			f.defaults = c.defaults
			b := t3codeTestBridge(t, f)
			params, _ := json.Marshal(map[string]any{"cwd": c.cwd, "prompt": "go", "launcher": c.launcher, "agent_type": c.kind, "model": c.mo})
			if _, err := b.RequestForTest(context.Background(), "session.start", params); err != nil {
				t.Fatalf("start: %v", err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.startModels) != 1 || f.startModels[0] != c.want {
				t.Errorf("started with %q, want %q", f.startModels, c.want)
			}
		})
	}
}

// A T3 Code that does not say what it offers (no orchestrator_capabilities) still starts a thread in a project with a
// default model, with that model; in a project with none the start fails as T3 Code would have refused it.
func TestT3CodeStartsWithTheProjectDefaultWhenProvidersAreNotListed(t *testing.T) {
	f := newFakeT3Code(t)
	useFakeT3Code(t, f)
	f.noCaps = true
	b := t3codeTestBridge(t, f)
	params, _ := json.Marshal(map[string]any{"cwd": "/code/demo/docs", "prompt": "go", "launcher": "claude"})
	if _, err := b.RequestForTest(context.Background(), "session.start", params); err != nil {
		t.Fatalf("a start in a project with a default model: %v", err)
	}
	params, _ = json.Marshal(map[string]any{"cwd": "/code/demo", "prompt": "go", "launcher": "claude"})
	if _, err := b.RequestForTest(context.Background(), "session.start", params); err == nil {
		t.Fatal("a start in a project with no default model was taken with no providers listed")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if want := []string{"proj-2 codex/gpt-5-mini"}; !slices.Equal(f.startModels, want) {
		t.Errorf("started with %q, want %q", f.startModels, want)
	}
}

// A launcher T3 Code has no usable provider for is refused with words the user can act on (launcher_kind_missing, a
// 409 from the hub), when the session would open and when its first message comes, and nothing starts.
func TestT3CodeRefusesALauncherItHasNoProviderFor(t *testing.T) {
	f := newFakeT3Code(t)
	useFakeT3Code(t, f)
	b := t3codeTestBridge(t, f)
	start := func(params map[string]any) (map[string]any, error) {
		raw, _ := json.Marshal(params)
		res, err := b.RequestForTest(context.Background(), "session.start", raw)
		row, _ := res.(map[string]any)
		return row, err
	}
	refused := func(err error, names ...string) {
		t.Helper()
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeLauncherKindMissing {
			t.Fatalf("err = %v, want a launcher_kind_missing refusal", err)
		}
		for _, name := range names {
			if !strings.Contains(re.Message, name) {
				t.Errorf("refusal %q does not name %q", re.Message, name)
			}
		}
	}

	// Antigravity is disabled in T3 Code: no waiting session opens for it, and the refusal names what can run.
	_, err := start(map[string]any{"cwd": "/code/demo", "launcher": "agy"})
	refused(err, "agy", "Codex", "Claude · Relay")
	// A kind T3 Code has no driver for, with its first message.
	_, err = start(map[string]any{"cwd": "/code/demo", "launcher": "traex", "prompt": "go"})
	refused(err, "traex")
	b.MuLockForTest()
	waiting := len(b.WaitingForTest())
	b.MuUnlockForTest()

	// A session opened for Codex whose provider is turned off before its first message.
	res, err := start(map[string]any{"cwd": "/code/demo", "launcher": "codex"})
	if err != nil {
		t.Fatalf("a Codex start: %v", err)
	}
	sid, _ := res["session"].(map[string]any)["session_id"].(string)
	f.mu.Lock()
	f.providers = t3codeFakeProviders()
	for _, p := range f.providers {
		p["constraints"] = []string{"Provider instance is disabled."}
	}
	f.mu.Unlock()
	send, _ := json.Marshal(map[string]any{"session_id": sid, "text": "hello"})
	_, err = b.RequestForTest(context.Background(), "session.send", send)
	refused(err, "codex", "在 T3 Code 的设置里打开")

	f.mu.Lock()
	defer f.mu.Unlock()
	if waiting != 0 || len(f.starts) != 0 || len(f.startModels) != 0 {
		t.Errorf("waiting sessions = %d, starts = %q, started with %q: want none", waiting, f.starts, f.startModels)
	}
}

// A thread seen in Persona is visited in T3 Code (node/t3codevisit): the bridge says it keeps a read mark (caps.seen),
// so the node tells it, and it sends the visit with a session of its own, revoked when the bridge stops.
func TestT3CodeThreadSeenInPersonaIsVisitedInT3Code(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = []map[string]any{{"threadId": "thr-1", "projectId": "proj-1", "title": "A thread", "status": "completed", "itemCount": 4},
		{"threadId": "thr-gone", "projectId": "proj-1", "title": "Deleted in T3 Code since", "status": "completed", "itemCount": 4}}
	n := startT3CodeTitles(t, f)
	if _, err := nodeCall(t, n, "session.seen", map[string]any{"session_id": "t3code-thr-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeCall(t, n, "session.seen", map[string]any{"session_id": "t3code-thr-gone"}); err == nil {
		t.Fatal("a visit T3 Code refused (the thread is gone there) was answered as done") // the manager logs the error
	}
	if got := f.seen.Threads(); !slices.Equal(got, []string{"thr-1"}) || f.seen.Live() != 1 {
		t.Fatalf("visited in T3 Code: %q with %d sessions, want thr-1 with one", got, f.seen.Live())
	}
	n.runtimeHost.setT3CodeBridge(false)
	if f.seen.Live() != 0 {
		t.Fatal("the session the visit was sent with was not revoked when the bridge stopped")
	}
}
