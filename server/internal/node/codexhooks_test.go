package node

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexHooksListTrustDoctor(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	for _, tc := range []struct {
		name, trust                              string
		code                                     int
		loadError, warning, foreign, missingData bool
		want                                     string
	}{
		{name: "trusted", trust: "trusted", want: DoctorOK},
		{name: "managed", trust: "managed", want: DoctorOK},
		{name: "untrusted", trust: "untrusted", want: DoctorWarn},
		{name: "modified", trust: "modified", want: DoctorWarn},
		{name: "load errors", trust: "trusted", loadError: true, want: DoctorWarn},
		{name: "warnings", trust: "trusted", warning: true, want: DoctorWarn},
		{name: "foreign untrusted", trust: "untrusted", foreign: true, want: DoctorWarn},
		{name: "disabled hooks", want: DoctorWarn},
		{name: "older server", code: -32601, want: DoctorOK},
		{name: "rpc failure", code: -32000, want: DoctorWarn},
		{name: "malformed response", missingData: true, want: DoctorWarn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := remoteTestNode(t)
			home := realPath(n.codexHome())
			path := filepath.Join(home, "hooks.json")
			if err := os.MkdirAll(home, 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := installCodexHooks(path, "personad codex-hook"); err != nil {
				t.Fatal(err)
			}
			f := &remoteFixture{home: home, response: func(method string, params map[string]any) (any, bool) {
				if method != "hooks/list" {
					return nil, false
				}
				cwds, ok := params["cwds"].([]any)
				if !ok || len(cwds) != 0 || len(params) != 1 {
					t.Errorf("hooks/list params = %+v", params)
				}
				if tc.code != 0 {
					return &codexError{Code: tc.code, Message: "fixture rejection"}, true
				}
				if tc.missingData {
					return map[string]any{}, true
				}
				if tc.name == "disabled hooks" {
					return map[string]any{"data": []any{}}, true
				}
				command := "personad codex-hook"
				if tc.foreign {
					command = "user-hook"
				}
				hooks := []any{map[string]any{"command": command, "handlerType": "command", "async": true,
					"timeoutSec": 5, "enabled": true, "eventName": "sessionStart", "trustStatus": tc.trust,
					"sourcePath": path, "source": "user", "isManaged": false, "key": "fixture", "currentHash": "fixture", "displayOrder": 0}}
				errors, warnings := []any{}, []string{}
				if tc.loadError {
					hooks = []any{} // A file that fails to load contributes an error, without hook metadata.
					errors = append(errors, map[string]any{"path": path, "message": "fixture load error"})
				}
				if tc.warning {
					warnings = append(warnings, "fixture warning")
				}
				return map[string]any{"data": []any{map[string]any{"cwd": n.home, "hooks": hooks, "errors": errors, "warnings": warnings}}}, true
			}}
			server := httptest.NewServer(http.HandlerFunc(f.serve))
			t.Cleanup(server.Close)
			connectFixtureEndpoint(t, n, home, "hooks", "ws"+strings.TrimPrefix(server.URL, "http"))
			e := newDoctorEnv(t)
			e.healthy(t)
			e.opts.CodexHooks = n.codexHooksCheckIn
			for _, lang := range []i18n.Lang{"en", "zh-Hans", "ja"} {
				e.opts.Lang = lang
				rep := RunDoctor(context.Background(), e.opts)
				c := wantStatus(t, rep, "codex-hooks", tc.want, "")
				if (tc.foreign || tc.name == "disabled hooks") && (len(c.Items) != 1 || c.Items[0] != i18n.T(lang, "node-doctor.codex_hooks_not_loaded", i18n.Args{"path": path})) {
					t.Fatalf("missing hook loading warning: %+v", c)
				}
				if c.Detail == "" || strings.Contains(c.Detail, "node-doctor.") || tc.want == DoctorWarn && (c.Hint == "" || len(c.Items) == 0) {
					t.Fatalf("unlocalized or unactionable check: %+v", c)
				}
				if c.Detail != i18n.T(lang, "node-doctor.codex_hooks_ok") && c.Detail != i18n.T(lang, "node-doctor.codex_hooks_warn") {
					t.Fatal(c.Detail)
				}
				count := 0
				for _, check := range rep.Checks {
					if check.Name == "codex-hooks" {
						count++
					}
				}
				if count != 1 {
					t.Fatalf("Doctor registered %d Codex checks", count)
				}
			}
		})
	}
}

func TestCodexHooksDoctorLocalValidation(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	for _, tc := range []struct {
		name   string
		mutate func(string)
		want   string
	}{
		{name: "installed", want: DoctorOK},
		{name: "missing", mutate: func(path string) { _ = os.Remove(path) }, want: DoctorWarn},
		{name: "malformed", mutate: func(path string) { _ = os.WriteFile(path, []byte("{"), 0o600) }, want: DoctorWarn},
		{name: "missing event", mutate: func(path string) { _ = os.WriteFile(path, []byte(`{"hooks":{}}`), 0o600) }, want: DoctorWarn},
		{name: "synchronous", mutate: func(path string) {
			b, _ := os.ReadFile(path)
			_ = os.WriteFile(path, []byte(strings.ReplaceAll(string(b), `"async": true`, `"async": false`)), 0o600)
		}, want: DoctorWarn},
		{name: "long timeout", mutate: func(path string) {
			b, _ := os.ReadFile(path)
			_ = os.WriteFile(path, []byte(strings.ReplaceAll(string(b), `"timeout": 5`, `"timeout": 60`)), 0o600)
		}, want: DoctorWarn},
		{name: "permission request", mutate: func(path string) {
			b, _ := os.ReadFile(path)
			var file map[string]json.RawMessage
			_ = json.Unmarshal(b, &file)
			var hooks map[string]json.RawMessage
			_ = json.Unmarshal(file["hooks"], &hooks)
			hooks["PermissionRequest"] = json.RawMessage(`[{"hooks":[{"type":"command","command":"personad codex-hook","async":true,"timeout":5}]}]`)
			file["hooks"], _ = json.Marshal(hooks)
			b, _ = json.Marshal(file)
			_ = os.WriteFile(path, b, 0o600)
		}, want: DoctorWarn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := remoteTestNode(t)
			if err := os.MkdirAll(n.codexHome(), 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(n.codexHome(), "hooks.json")
			if _, err := installCodexHooks(path, "personad codex-hook"); err != nil {
				t.Fatal(err)
			}
			if tc.mutate != nil {
				tc.mutate(path)
			}
			before, _ := os.ReadFile(path)
			c, ok := n.codexHooksCheckIn(context.Background(), "en")
			if !ok || c.Status != tc.want {
				t.Fatalf("check = %+v, present=%v", c, ok)
			}
			after, _ := os.ReadFile(path)
			if string(before) != string(after) {
				t.Fatal("Doctor modified hook configuration")
			}
		})
	}
}

func TestCodexHooksDoctorChecksEveryHome(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	n := remoteTestNode(t)
	other := realPath(t.TempDir())
	n.configureCodex(proto.CodexConfig{Homes: []string{other}})
	if err := os.MkdirAll(n.codexHome(), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := installCodexHooks(filepath.Join(n.codexHome(), "hooks.json"), "personad codex-hook"); err != nil {
		t.Fatal(err)
	}
	c, ok := n.codexHooksCheckIn(context.Background(), "en")
	if !ok || c.Status != DoctorWarn || len(c.Items) != 1 || !strings.Contains(c.Items[0], other) {
		t.Fatalf("missing home: %+v", c)
	}
	if _, err := installCodexHooks(filepath.Join(other, "hooks.json"), "personad codex-hook"); err != nil {
		t.Fatal(err)
	}
	if c, ok := n.codexHooksCheckIn(context.Background(), "en"); !ok || c.Status != DoctorOK {
		t.Fatalf("installed homes: %+v", c)
	}
	release := make(chan struct{})
	defer close(release)
	codexHookHomes.probe(other, time.Now(), func() []string { <-release; return nil })
	n.bin = "personad"
	n.ensureCodexHooks([]string{other, realPath(n.codexHome())})
	installed, _ := os.ReadFile(filepath.Join(n.codexHome(), "hooks.json"))
	if c, _ := n.codexHooksCheckIn(context.Background(), "en"); !strings.Contains(string(installed), "--persona-home") || len(c.Items) != 1 || !strings.Contains(c.Items[0], other) {
		t.Fatalf("blocked home affected the healthy home: %+v", c)
	}
	noCodex, home := testNode(t)
	if _, ok := noCodex.codexHooksCheckIn(context.Background(), "en"); ok {
		t.Fatal("check shown without Codex")
	}
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	fallback := codexHooksCheckFromNode(filepath.Join(home, "missing.sock"), home)
	if c, ok := fallback(context.Background(), "ja"); !ok || c.Status != DoctorWarn {
		t.Fatalf("offline doctor fallback: %+v, %v", c, ok)
	}
}

func TestCodexHooksListRespectsCallerDeadline(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	n := remoteTestNode(t)
	f, c := connectRemoteFixture(t, n, n.codexHome(), "hooks")
	f.mu.Lock()
	f.drop = "hooks/list"
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := c.codexHooksTrust(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline: %v", err)
	}
	if entries, err := (&codexRemote{}).codexHooksTrust(context.Background()); err != nil || entries != nil {
		t.Fatalf("disconnected server: %v, %v", entries, err)
	}
}

func TestCodexHooksDoctorReadsResidentNode(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	e := newDoctorEnv(t)
	if err := os.MkdirAll(e.n.codexHome(), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(e.n.codexHome(), "hooks.json")
	if _, err := installCodexHooks(path, "personad codex-hook"); err != nil {
		t.Fatal(err)
	}
	e.listenNode(t, e.opts.NodeSock)
	// The fallback home deliberately has no Codex: a successful result must come from the resident node.
	check := codexHooksCheckFromNode(e.opts.NodeSock, t.TempDir())
	for _, lang := range []i18n.Lang{"en", "zh-Hans", "ja"} {
		c, ok := check(context.Background(), lang)
		if !ok || c.Status != DoctorOK || c.Detail != i18n.T(lang, "node-doctor.codex_hooks_ok") {
			t.Fatalf("resident check: %+v, %v", c, ok)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if c, ok := check(context.Background(), "en"); !ok || c.Status != DoctorWarn {
		t.Fatalf("resident missing hooks: %+v, %v", c, ok)
	}
}

func TestCodexHookReportsTurnsWithoutRebindingToSubagents(t *testing.T) {
	n := remoteTestNode(t)
	home := filepath.Join(realPath(t.TempDir()), "codex-profile")
	path := filepath.Join(home, "sessions", "2026", "01", "01", "rollout-"+remoteRaw+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	const pane = "w1:p1"
	a := host.Agent{Agent: "codex", PaneID: pane, ForegroundPID: 42}
	report := codexHookReport{SessionID: remoteRaw, Cwd: n.home, TranscriptPath: path, ParentPID: 42}
	send := func(event string) {
		t.Helper()
		report.Event = event
		body, _ := json.Marshal(report)
		if !n.handleCodexHook(sockRequest{Pane: pane, Input: body}) {
			t.Fatalf("%s was refused", event)
		}
	}
	send("SessionStart")
	id := n.codexHookPane(a)
	src, ok := n.codexSource(id)
	if !ok || src.thread != remoteRaw || src.path != path || id == remoteRaw {
		t.Fatalf("profile binding = %q, %+v", id, src)
	}
	report.TurnID, report.Tool, report.ToolUseID = "turn-1", "request_user_input", "call-1"
	for _, step := range []struct{ event, status string }{
		{"UserPromptSubmit", proto.StatusWorking}, {"PreToolUse", proto.StatusBlocked}, {"PostToolUse", proto.StatusWorking},
		{"PreToolUse", proto.StatusWorking}, {"Stop", proto.StatusWorking}, {"Interrupt", proto.StatusDone}, {"PostToolUse", proto.StatusDone},
	} {
		send(step.event)
		var row proto.Session
		n.codexHook(id).apply(&row, quickMeta{})
		if row.Status != step.status || row.Cwd != n.home {
			t.Fatalf("%s gave status %q, cwd %q", step.event, row.Status, row.Cwd)
		}
	}
	report.AgentID = remoteOther
	send("SubagentStart")
	send("SubagentStop")
	if got := n.codexHookPane(a); got != id || n.codexHook(id).status != proto.StatusDone {
		t.Fatalf("subagent changed parent pane or turn: %q", got)
	}
	n.codices.byPane = map[string]string{pane: home}
	writeFile(t, filepath.Join(home, "session_index.jsonl"), `{"id":"`+remoteOther+`","thread_name":"Resumed"}`+"\n")
	for _, current := range []host.Agent{
		{PaneID: pane, ForegroundPID: 42, AgentSession: &host.AgentSession{Kind: "id", Value: remoteOther}},
		{PaneID: pane, ForegroundPID: 42, Title: "Resumed | Work"},
	} {
		match, ok := n.codexPaneIdentity(current, id, false, nil, time.Now().Add(time.Second))
		if !ok || match.id != n.codexPublicID(home, remoteOther) {
			t.Fatalf("current pane lost to cached hook: %+v", match)
		}
	}
	a.ForegroundPID++
	if got := n.codexHookPane(a); got != "" {
		t.Fatalf("another process inherited %q", got)
	}
	// Codex internal guardian approval-review and one-shot exec hooks are ignored before registering or mutating state.
	for _, src := range []struct{ id, meta string }{
		{"019c0000-0000-7000-8000-000000000091", `{"type":"session_meta","payload":{"id":"019c0000-0000-7000-8000-000000000091","source":{"subagent":{"other":"guardian"}}}}`},
		{"019c0000-0000-7000-8000-000000000092", `{"type":"session_meta","payload":{"id":"019c0000-0000-7000-8000-000000000092","source":"exec"}}`},
	} {
		rp := filepath.Join(home, "sessions", "2026", "01", "01", "rollout-"+src.id+".jsonl")
		writeFile(t, rp, src.meta+"\n")
		body, _ := json.Marshal(codexHookReport{Event: "UserPromptSubmit", SessionID: src.id, Cwd: n.home, TranscriptPath: rp, ParentPID: 42})
		if n.handleCodexHook(sockRequest{Pane: pane, Input: body}) {
			t.Fatalf("guardian/exec hook %s was accepted", src.id)
		}
	}
}
