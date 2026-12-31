//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexHooksListTrustDoctor(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	agentSandboxFakes(t, macSandbox)
	const (
		claudeCodexUA = "persona/0.163.0-alpha.10.2 (macos; aarch64) claude-codex (persona; fixture)"
		nativeCodexUA = "persona/0.177.3 (Mac OS 27.2.1; arm64) dumb (persona; fixture)"
	)
	for _, tc := range []struct {
		name, trust                                                           string
		userAgent, platformOs                                                 any
		code                                                                  int
		loadError, warning, foreign, missingData, skipHooks, colocatedAdapter bool
		want                                                                  string
	}{
		{name: "trusted", trust: "trusted", want: doctor.DoctorOK},
		{name: "managed", trust: "managed", want: doctor.DoctorOK},
		{name: "untrusted", trust: "untrusted", want: doctor.DoctorWarn},
		{name: "modified", trust: "modified", want: doctor.DoctorWarn},
		{name: "load errors", trust: "trusted", loadError: true, want: doctor.DoctorWarn},
		{name: "warnings", trust: "trusted", warning: true, want: doctor.DoctorWarn},
		{name: "foreign untrusted", trust: "untrusted", foreign: true, want: doctor.DoctorWarn},
		{name: "disabled hooks", want: doctor.DoctorWarn},
		{name: "older server", code: -32601, want: doctor.DoctorOK},
		{name: "rpc failure", code: -32000, want: doctor.DoctorWarn},
		{name: "malformed response", missingData: true, want: doctor.DoctorWarn},
		{name: "claude-codex adapter", userAgent: claudeCodexUA, platformOs: "macos", foreign: true, skipHooks: true, want: doctor.DoctorOK},
		{name: "native TERM_PROGRAM=claude-codex", userAgent: "persona/0.177.3 (Mac OS 27.2.1; arm64) claude-codex (persona; fixture)", platformOs: "macos", foreign: true, want: doctor.DoctorWarn},
		{name: "non-string initialize metadata", userAgent: 123, platformOs: map[string]any{"name": "macos"}, foreign: true, want: doctor.DoctorWarn},
		{name: "mismatched client name", userAgent: "codex-app/0.163.0-alpha.10.2 (macos; aarch64) claude-codex (codex-app; fixture)", platformOs: "macos", foreign: true, want: doctor.DoctorWarn},
		{name: "mismatched client version", userAgent: "persona/0.163.0-alpha.10.2 (macos; aarch64) claude-codex (persona; other)", platformOs: "macos", foreign: true, want: doctor.DoctorWarn},
		{name: "spoofed client name", userAgent: "claude-codex/0.177.3 (Mac OS 27.2.1; arm64) dumb (claude-codex; fixture)", platformOs: "macos", foreign: true, want: doctor.DoctorWarn},
		{name: "originator suffix", userAgent: "persona/0.177.3 (macos; aarch64) claude-codex-extra (persona; fixture)", platformOs: "macos", foreign: true, want: doctor.DoctorWarn},
		{name: "co-located native trusted", userAgent: nativeCodexUA, platformOs: "macos", trust: "trusted", colocatedAdapter: true, want: doctor.DoctorOK},
		{name: "co-located native not loaded", userAgent: nativeCodexUA, platformOs: "macos", foreign: true, colocatedAdapter: true, want: doctor.DoctorWarn},
		{name: "co-located native untrusted", userAgent: nativeCodexUA, platformOs: "macos", trust: "untrusted", colocatedAdapter: true, want: doctor.DoctorWarn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := remoteTestNode(t)
			n.Version = "fixture"
			home := realPath(n.codexHome())
			path := filepath.Join(home, "hooks.json")
			if err := os.MkdirAll(home, 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := codexhooks.InstallHooks(path, "personad codex-hook"); err != nil {
				t.Fatal(err)
			}
			f := &remoteFixture{home: home, response: func(method string, params map[string]any) (any, bool) {
				if method == "initialize" && (tc.userAgent != nil || tc.platformOs != nil) {
					return map[string]any{"codexHome": home, "userAgent": tc.userAgent, "platformOs": tc.platformOs}, true
				}
				if method != "hooks/list" {
					return nil, false
				}
				cwds, ok := params["cwds"].([]any)
				if !ok || len(cwds) != 0 || len(params) != 1 {
					t.Errorf("hooks/list params = %+v", params)
				}
				if tc.code != 0 {
					return &nodekit.CodexError{Code: tc.code, Message: "fixture rejection"}, true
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
			var adapterFix *remoteFixture
			if tc.colocatedAdapter {
				adapterFix = &remoteFixture{home: home, response: func(method string, _ map[string]any) (any, bool) {
					if method == "initialize" {
						return map[string]any{"codexHome": home, "userAgent": claudeCodexUA, "platformOs": "macos"}, true
					}
					return map[string]any{"data": []any{}}, method == "hooks/list"
				}}
				adapterSrv := httptest.NewServer(http.HandlerFunc(adapterFix.serve))
				t.Cleanup(adapterSrv.Close)
				connectFixtureEndpoint(t, n, home, "adapter", "ws"+strings.TrimPrefix(adapterSrv.URL, "http"))
			}
			e := newDoctorEnv(t)
			e.healthy(t)
			e.opts.CodexHooks = n.codexHooksCheckIn
			for _, lang := range []i18n.Lang{"en", "zh-Hans", "ja"} {
				e.opts.Lang = lang
				rep := runDoctorTest(context.Background(), e.opts)
				c := wantStatus(t, rep, "codex-hooks", tc.want, "")
				if ((tc.foreign && !tc.skipHooks) || tc.name == "disabled hooks") && (len(c.Items) != 1 || c.Items[0] != i18n.T(lang, "node-doctor.codex_hooks_not_loaded", i18n.Args{"path": path})) {
					t.Fatalf("missing hook loading warning: %+v", c)
				}
				if tc.colocatedAdapter && tc.trust == "untrusted" && (len(c.Items) != 1 || c.Items[0] != i18n.T(lang, "node-doctor.codex_hooks_trust", i18n.Args{"path": path, "status": "untrusted"})) {
					t.Fatalf("missing trust warning: %+v", c)
				}
				if c.Detail == "" || strings.Contains(c.Detail, "node-doctor.") || tc.want == doctor.DoctorWarn && (c.Hint == "" || len(c.Items) == 0) {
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
			wantCalls := 3
			if tc.skipHooks {
				wantCalls = 0
				// Local hooks.json validation still runs even when a claude-codex remote is connected.
				if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
				wantStatus(t, runDoctorTest(context.Background(), e.opts), "codex-hooks", doctor.DoctorWarn, "")
			}
			if got := f.count("hooks/list"); got != wantCalls {
				t.Fatalf("hooks/list calls = %d, want %d", got, wantCalls)
			}
			if adapterFix != nil && adapterFix.count("hooks/list") != 0 {
				t.Fatalf("co-located claude-codex adapter received %d hooks/list calls, want 0", adapterFix.count("hooks/list"))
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
	if _, err := codexhooks.InstallHooks(filepath.Join(n.codexHome(), "hooks.json"), "personad codex-hook"); err != nil {
		t.Fatal(err)
	}
	c, ok := n.codexHooksCheckIn(context.Background(), "en")
	if !ok || c.Status != doctor.DoctorWarn || len(c.Items) != 1 || !strings.Contains(c.Items[0], other) {
		t.Fatalf("missing home: %+v", c)
	}
	if _, err := codexhooks.InstallHooks(filepath.Join(other, "hooks.json"), "personad codex-hook"); err != nil {
		t.Fatal(err)
	}
	if c, ok := n.codexHooksCheckIn(context.Background(), "en"); !ok || c.Status != doctor.DoctorOK {
		t.Fatalf("installed homes: %+v", c)
	}
	release := make(chan struct{})
	defer close(release)
	codexHookHomes.Probe(other, time.Now(), func() []string { <-release; return nil })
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
	if c, ok := fallback(context.Background(), "ja"); !ok || c.Status != doctor.DoctorWarn {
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
	if _, err := codexhooks.InstallHooks(path, "personad codex-hook"); err != nil {
		t.Fatal(err)
	}
	e.listenNode(t, e.opts.NodeSock)
	// The fallback home deliberately has no Codex: a successful result must come from the resident node.
	check := codexHooksCheckFromNode(e.opts.NodeSock, t.TempDir())
	for _, lang := range []i18n.Lang{"en", "zh-Hans", "ja"} {
		c, ok := check(context.Background(), lang)
		if !ok || c.Status != doctor.DoctorOK || c.Detail != i18n.T(lang, "node-doctor.codex_hooks_ok") {
			t.Fatalf("resident check: %+v, %v", c, ok)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if c, ok := check(context.Background(), "en"); !ok || c.Status != doctor.DoctorWarn {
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
	report := codexhooks.Report{SessionID: remoteRaw, Cwd: n.home, TranscriptPath: path, ParentPID: 42}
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
		body, _ := json.Marshal(codexhooks.Report{Event: "UserPromptSubmit", SessionID: src.id, Cwd: n.home, TranscriptPath: rp, ParentPID: 42})
		if n.handleCodexHook(sockRequest{Pane: pane, Input: body}) {
			t.Fatalf("guardian/exec hook %s was accepted", src.id)
		}
	}
}
