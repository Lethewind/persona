package inboxreconcile_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile/spaceprofileadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func makeTestSpaceJudge(dataDir string, tracks ...spaceprofileadapt.Record) func(string) (bool, bool) {
	var cat spaceprofileadapt.Catalog
	cat.AddStateDir(".persona")
	if dataDir != "" {
		cat.SetDataDir(identity.NodePath(dataDir))
	}
	for _, rec := range tracks {
		cat.Add(rec)
	}
	return func(p string) (bool, bool) {
		v := cat.JudgeWorkdir(identity.NodePath(p))
		return v == spaceprofile.WorkdirVerdictRejectAssistant(), v.Rejected() && v != spaceprofile.WorkdirVerdictRejectAssistant()
	}
}

func TestGuardInboxAgentCwdMatrix(t *testing.T) {
	judgeDefault := makeTestSpaceJudge("", spaceprofileadapt.Record{Slug: "qa-notes", DirName: "tracks/qa-notes"})
	judgeCustomData := makeTestSpaceJudge("/state", spaceprofileadapt.Record{Slug: "qa-notes", DirName: "tracks/qa-notes"})

	t.Run("main assistant workspace and subdirectories silently fall back", func(t *testing.T) {
		cases := []struct {
			name     string
			raw      string
			home     string
			homeReal string
			judge    func(string) (bool, bool)
		}{
			{"tilde root with home", "~/.persona/assistant", "/home/alice", "", judgeDefault},
			{"tilde root without home", "~/.persona/assistant", "", "", judgeDefault},
			{"tilde trailing slash", "~/.persona/assistant/", "/home/alice", "", judgeDefault},
			{"tilde dot segment", "~/.persona/assistant/.", "/home/alice", "", judgeDefault},
			{"tilde subdir with home", "~/.persona/assistant/memory/notes", "/home/alice", "", judgeDefault},
			{"tilde subdir without home", "~/.persona/assistant/sub", "", "", judgeDefault},
			{"dollar HOME root with home", "$HOME/.persona/assistant", "/home/alice", "", judgeDefault},
			{"dollar HOME root without home", "$HOME/.persona/assistant", "", "", judgeDefault},
			{"braced HOME subdir", "${HOME}/.persona/assistant/work/tmp", "/home/alice", "", judgeDefault},
			{"absolute root", "/home/alice/.persona/assistant", "/home/alice", "", judgeDefault},
			{"absolute subdir", "/home/alice/.persona/assistant/logs/run", "/home/alice", "", judgeDefault},
			{"traversal back into assistant", "/home/alice/.persona/assistant/../assistant/sub", "/home/alice", "", judgeDefault},
			{"manager assistant dir", "/home/alice/.persona/assistant-m-0a1b", "/home/alice", "", judgeDefault},
			{"manager assistant subdir", "/home/alice/.persona/assistant-m-0a1b/sub", "/home/alice", "", judgeDefault},
			{"custom data dir root", "/state/assistant", "/home/alice", "", judgeCustomData},
			{"custom data dir subdir", "/state/assistant/nested", "/home/alice", "", judgeCustomData},
			{"home symlink real path", "/mnt/homes/alice/.persona/assistant/sub", "/home/alice", "/mnt/homes/alice", judgeDefault},
			{"windows assistant path", `C:\Users\alice\.persona\assistant`, `C:\Users\alice`, "", judgeDefault},
			{"windows assistant subdir", `C:\Users\alice\.persona\assistant\sub`, `C:\Users\alice`, "", judgeDefault},
			{"windows tilde subdir without home", `~\.persona\assistant\sub`, "", "", judgeDefault},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, fellBack, err := inboxreconcile.GuardInboxAgentCwd(
					tc.raw, tc.home, tc.homeReal, "", "", true, tc.judge, identity.IsMainAssistantDir, identity.SpaceAt,
				)
				if err != nil || !fellBack || got != "" {
					t.Fatalf("suggest fallback(%q): got=(%q, fellBack=%v, err=%v), want (\"\", true, nil)", tc.raw, got, fellBack, err)
				}
				gotConfirm, fellBackConfirm, errConfirm := inboxreconcile.GuardInboxAgentCwd(
					tc.raw, tc.home, tc.homeReal, "", "~", false, tc.judge, identity.IsMainAssistantDir, identity.SpaceAt,
				)
				if errConfirm != nil || !fellBackConfirm || gotConfirm != "~" {
					t.Fatalf("confirm fallback(%q): got=(%q, fellBack=%v, err=%v), want (\"~\", true, nil)", tc.raw, gotConfirm, fellBackConfirm, errConfirm)
				}
			})
		}
	})

	t.Run("protected Space boundaries hard reject on suggest and never rewrite on confirm", func(t *testing.T) {
		cases := []struct {
			name        string
			raw         string
			callerSpace string
			wantSubstr  string
		}{
			{"space track root", "/home/alice/.persona/tracks/qa-notes", "", "protected Space directory"},
			{"tilde space track root", "~/.persona/tracks/qa-notes", "", "protected Space directory"},
			{"dollar HOME space root", "$HOME/.persona/tracks/qa-notes", "", "protected Space directory"},
			{"space outside workdir", "/home/alice/.persona/tracks/qa-notes/scratch", "", "protected Space directory"},
			{"space traversal escape", "/home/alice/.persona/tracks/qa-notes/work/../scratch", "", "protected Space directory"},
			{"health space root", "/home/alice/.persona/health", "", "protected Space directory"},
			{"health outside workdir", "/home/alice/.persona/health/reports", "", "protected Space directory"},
			{"cross-space even inside workdir", "/home/alice/.persona/tracks/qa-notes/work/job", "other-space", "another Space"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, fellBack, err := inboxreconcile.GuardInboxAgentCwd(
					tc.raw, "/home/alice", "", tc.callerSpace, "", true, judgeDefault, identity.IsMainAssistantDir, identity.SpaceAt,
				)
				if err == nil || fellBack || !strings.Contains(err.Error(), tc.wantSubstr) {
					t.Fatalf("suggest space reject(%q): fellBack=%v err=%v, want error containing %q", tc.raw, fellBack, err, tc.wantSubstr)
				}
				gotConfirm, fellBackConfirm, errConfirm := inboxreconcile.GuardInboxAgentCwd(
					tc.raw, "/home/alice", "", tc.callerSpace, "~", false, judgeDefault, identity.IsMainAssistantDir, identity.SpaceAt,
				)
				if errConfirm != nil || fellBackConfirm || gotConfirm != tc.raw {
					t.Fatalf("confirm must not silently rewrite space path(%q): got=(%q, %v, %v)", tc.raw, gotConfirm, fellBackConfirm, errConfirm)
				}
			})
		}
	})

	t.Run("empty, valid project paths, escaped sibling paths, and permitted space workdirs pass unchanged", func(t *testing.T) {
		allowed := []struct {
			name        string
			raw         string
			callerSpace string
		}{
			{"empty", "", ""},
			{"whitespace only", "   ", ""},
			{"project dir", "/work/acme-repo", ""},
			{"tilde project", "~/projects/acme-repo", ""},
			{"escaped out of assistant", "/home/alice/.persona/assistant/../project", ""},
			{"non-manager prefix sibling", "/home/alice/.persona/assistant-bin/tool", ""},
			{"non-state assistant dir", "/home/alice/projects/assistant/src", ""},
			{"space work root", "/home/alice/.persona/tracks/qa-notes/work", ""},
			{"space work child", "/home/alice/.persona/tracks/qa-notes/work/sub", ""},
			{"same-space work child", "/home/alice/.persona/tracks/qa-notes/work/sub", "qa-notes"},
			{"health work child", "/home/alice/.persona/health/work/job", ""},
		}
		for _, tc := range allowed {
			t.Run(tc.name, func(t *testing.T) {
				got, fellBack, err := inboxreconcile.GuardInboxAgentCwd(
					tc.raw, "/home/alice", "", tc.callerSpace, "", true, judgeDefault, identity.IsMainAssistantDir, identity.SpaceAt,
				)
				want := strings.TrimSpace(tc.raw)
				if err != nil || fellBack || got != want {
					t.Fatalf("allowed(%q): got=(%q, fellBack=%v, err=%v), want (%q, false, nil)", tc.raw, got, fellBack, err, want)
				}
			})
		}
	})
}

func TestFormatAgentConfirmFailureReasonAndSanitization(t *testing.T) {
	t.Run("surfaces wrapped controlled i18n workspace error in all locales", func(t *testing.T) {
		wrapped := fmt.Errorf("%w; no agent was started", i18n.Err("rpc-errors.agent_assistant_workspace"))
		for _, lang := range []i18n.Lang{i18n.ZhHans, i18n.En, i18n.Ja} {
			got := inboxreconcile.FormatAgentConfirmFailureReason(lang, false, wrapped)
			base := i18n.T(lang, "assistant-inbox_chain.failed_agent")
			detail := i18n.T(lang, "rpc-errors.agent_assistant_workspace")
			if !strings.Contains(got, base) || !strings.Contains(got, detail) {
				t.Fatalf("lang=%s: got=%q, want both base %q and detail %q", lang, got, base, detail)
			}
		}
	})

	t.Run("surfaces controlled space workspace and rpc errors", func(t *testing.T) {
		spaceErr := fmt.Errorf("%w; no agent was started", i18n.Err("assistant-tasks_workspace.space_cross"))
		got := inboxreconcile.FormatAgentConfirmFailureReason(i18n.En, false, spaceErr)
		if !strings.Contains(got, "another Space") {
			t.Fatalf("expected space_cross reason, got %q", got)
		}

		rpcTarget := &rpc.Error{Code: "agent_target_unavailable", Message: "this inbox item no longer links that Agent session"}
		gotCont := inboxreconcile.FormatAgentConfirmFailureReason(i18n.En, true, rpcTarget)
		if !strings.Contains(gotCont, "Couldn’t send follow-up") || !strings.Contains(gotCont, "no longer links that Agent session") {
			t.Fatalf("expected controlled rpc target error, got %q", gotCont)
		}

		rpcOffline := &rpc.Error{Code: "machine_offline", Message: "internal host socket details /var/run/x.sock"}
		gotOff := inboxreconcile.FormatAgentConfirmFailureReason(i18n.ZhHans, false, rpcOffline)
		if !strings.Contains(gotOff, i18n.T(i18n.ZhHans, "rpc-errors.offline")) || strings.Contains(gotOff, "/var/run") {
			t.Fatalf("expected localized offline error without raw socket path, got %q", gotOff)
		}

		for _, sentinel := range []error{db.ErrConversationDeleted, apierr.ErrOffline, assistantwire.ErrNoDevice, apierr.ErrReconnecting} {
			if detail := inboxreconcile.SafeAgentConfirmErrorDetail(i18n.En, sentinel); detail == "" {
				t.Fatalf("expected non-empty controlled detail for sentinel %v", sentinel)
			}
		}
	})

	t.Run("never leaks raw stderr, local paths, or credentials", func(t *testing.T) {
		baseEn := i18n.T(i18n.En, "assistant-inbox_chain.failed_agent")
		baseZh := i18n.T(i18n.ZhHans, "assistant-inbox_chain.failed_agent")
		leaks := []error{
			errors.New("fork/exec /opt/internal/bin: permission denied; token=sk-test-0000"),
			&rpc.Error{Code: "internal", Message: "stderr: /home/alice/private/key.pem bearer abc123"},
			&rpc.Error{Code: "", Message: "raw transport error at /tmp/secret"},
			&rpc.Error{Code: "agent_target_unavailable", Message: "failed reading /home/alice/secret token=xyz"},
			i18n.Err("rpc-errors.fork_resume_failed", i18n.Args{"detail": "stderr: /home/alice/.ssh/id"}),
			i18n.Err("assistant-tasks_workspace.busy", i18n.Args{"id": "t1", "title": "x", "machine": "m1", "path": "/home/alice/private"}),
			i18n.Err("assistant-execution.reason_machine_offline", i18n.Args{"machine": "/home/alice/secret"}),
		}
		for _, err := range leaks {
			if got := inboxreconcile.FormatAgentConfirmFailureReason(i18n.En, false, err); got != baseEn {
				t.Fatalf("leaked detail for %v: got %q, want generic %q", err, got, baseEn)
			}
			if got := inboxreconcile.FormatAgentConfirmFailureReason(i18n.ZhHans, false, err); got != baseZh {
				t.Fatalf("leaked zh detail for %v: got %q, want generic %q", err, got, baseZh)
			}
		}
	})
}

func TestClassifySuggestionRouteErrorWorkspaceRefusals(t *testing.T) {
	wrapped := fmt.Errorf("%w; no agent was started", i18n.Err("rpc-errors.agent_assistant_workspace"))
	status, code, key, withItem, structured := inboxreconcile.ClassifySuggestionRouteError(
		wrapped, nil, nil, nil, nil, nil, nil, nil, nil, nil, false,
	)
	if status != http.StatusConflict || code != "agent_assistant_workspace" || key != "rpc-errors.agent_assistant_workspace" || !withItem || !structured {
		t.Fatalf("unexpected wrapped workspace classification: status=%d code=%q key=%q withItem=%v structured=%v", status, code, key, withItem, structured)
	}

	spaceErr := fmt.Errorf("%w; no agent was started", i18n.Err("assistant-tasks_workspace.space_cross"))
	status, code, key, withItem, structured = inboxreconcile.ClassifySuggestionRouteError(
		spaceErr, nil, nil, nil, nil, nil, nil, nil, nil, nil, false,
	)
	if status != http.StatusConflict || code != "invalid_workspace" || key != "assistant-tasks_workspace.space_cross" || !withItem || !structured {
		t.Fatalf("unexpected space workspace classification: status=%d code=%q key=%q withItem=%v structured=%v", status, code, key, withItem, structured)
	}

	// Unknown errors keep returning status 0 so existing send-error handling is untouched.
	status, _, _, _, _ = inboxreconcile.ClassifySuggestionRouteError(
		errors.New("unclassified network blip"), nil, nil, nil, nil, nil, nil, nil, nil, nil, false,
	)
	if status != 0 {
		t.Fatalf("unknown error should not match route classifier, got status=%d", status)
	}
}

type cwdTestHub struct {
	*routingTestHub
	cfgMu    sync.Mutex
	devices  []assistant.Device
	startErr error
}

func newCwdTestHub(devices []assistant.Device, sessions ...proto.Session) *cwdTestHub {
	return &cwdTestHub{
		routingTestHub: newRoutingTestHub(sessions...),
		devices:        devices,
	}
}

func (h *cwdTestHub) setStartErr(err error) {
	h.cfgMu.Lock()
	h.startErr = err
	h.cfgMu.Unlock()
}

func (h *cwdTestHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistant.DeviceDevicesList:
		h.cfgMu.Lock()
		devs := append([]assistant.Device(nil), h.devices...)
		h.cfgMu.Unlock()
		return json.Marshal(map[string]any{"devices": devs, "complete": true})
	case assistant.DeviceSessionStart:
		h.cfgMu.Lock()
		se := h.startErr
		h.cfgMu.Unlock()
		if se != nil {
			var parsed map[string]any
			_ = json.Unmarshal(call.Params, &parsed)
			h.rpcMu.Lock()
			h.rpcCalls = append(h.rpcCalls, capturedRPC{device: call.Device, method: call.Method, params: parsed})
			h.rpcMu.Unlock()
			return nil, se
		}
	}
	return h.routingTestHub.DeviceCall(ctx, call)
}

func postInboxRetryHTTP(t *testing.T, svc *assistant.Service, itemID string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/"+itemID+"/retry", nil)
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func seedOpenInboxItemForCwdTest(t *testing.T, st *failingReconcileStore, itemID, turn string, extra map[string]any) {
	t.Helper()
	now := time.Now().UTC()
	doc := map[string]any{
		"id":         itemID,
		"source":     "lark",
		"kind":       assistant.KindDM,
		"title":      "Inspect build failure",
		"last":       "701",
		"triaged_at": "701",
		"tier":       assistant.TierAction,
		"summary":    "Investigate build failure logs",
		"context":    "Colleague: can you check why the integration build failed?",
		"started_at": now,
		"updated_at": now,
		"handling": map[string]any{
			"owner":      assistant.HandlingOwner,
			"state":      assistant.HandlingLooking,
			"machine_id": "server",
			"session_id": "s-proc",
			"since":      now,
		},
		"agent": map[string]any{
			"state":           assistant.AgentRunning,
			"machine_id":      "server",
			"session_id":      "s-proc",
			"of":              "701",
			"processing_turn": turn,
		},
		"chain": []map[string]any{
			{
				"id":   "c1",
				"at":   now.Add(-time.Minute),
				"kind": assistant.ChainAgent,
				"text": "Started a sub-session: Build helper",
				"link": map[string]any{"type": assistant.LinkSession, "machine_id": "server", "session_id": "ag-linked"},
			},
		},
	}
	for k, v := range extra {
		doc[k] = v
	}
	seedInboxItemJSON(t, st, doc)
}

func TestServiceInboxSuggestAndConfirmAgentCwdGuard(t *testing.T) {
	ctx := t.Context()
	devices := []assistant.Device{
		{ID: "server", Name: "Server", Home: "/home/tester", Online: true, Reachable: true},
		{ID: "worker", Name: "Worker", Home: "/home/worker", DataDir: "/custom/state", Online: true, Reachable: true},
	}

	t.Run("inbox_suggest silently resets main assistant cwd and confirms cleanly", func(t *testing.T) {
		st := &failingReconcileStore{}
		hub := newCwdTestHub(devices,
			proto.Session{MachineID: "server", SessionID: "s-proc", Assistant: true, Status: proto.StatusIdle, Capabilities: &proto.SessionCapabilities{Read: true, Send: true}},
			proto.Session{MachineID: "server", SessionID: "ag-linked", Title: "Build helper", Cwd: "/work/app", Agent: "claude", Status: proto.StatusIdle, StartedByPersona: true, Capabilities: &proto.SessionCapabilities{Read: true, Send: true}},
		)
		const itemID = "lark:cwd:fallback"
		seedOpenInboxItemForCwdTest(t, st, itemID, "turn-1", nil)
		svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: safeTestLogf(t)})

		for _, tc := range []struct {
			name    string
			machine string
			cwd     string
		}{
			{"default machine tilde assistant", "", "~/.persona/assistant"},
			{"default machine dollar HOME subdir", "", "$HOME/.persona/assistant/sub"},
			{"explicit machine absolute assistant", "server", "/home/tester/.persona/assistant"},
			{"explicit machine custom data dir subdir", "worker", "/custom/state/assistant/tmp"},
		} {
			payload := map[string]any{
				"kind":            "agent",
				"text":            "Inspect build logs and summarize the root cause",
				"cwd":             tc.cwd,
				"processing_turn": "turn-1",
			}
			if tc.machine != "" {
				payload["machine"] = tc.machine
			}
			raw, _ := json.Marshal(payload)
			res := svc.Tool(ctx, assistant.ToolCall{MachineID: "server", SessionID: "s-proc", Name: "inbox_suggest", Arguments: raw})
			if res.IsError {
				t.Fatalf("%s: expected silent fallback success, got error: %+v", tc.name, res)
			}
			if len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, inboxreconcile.InboxSuggestCwdFallbackNotice) {
				t.Fatalf("%s: expected fallback notice in tool reply, got: %+v", tc.name, res.Content)
			}
			stored := readStoredInboxItem(t, st, itemID)
			if stored.Suggestion == nil || stored.Suggestion.Cwd != "" {
				t.Fatalf("%s: expected stored suggestion cwd cleared, got %+v", tc.name, stored.Suggestion)
			}
		}

		// Confirm the latest suggestion (on worker): must return HTTP 200 and launch in worker's home (~), never 502.
		latest := readStoredInboxItem(t, st, itemID)
		code, out := postInboxSuggestionHTTP(t, svc, itemID, map[string]any{"version": latest.Suggestion.Version, "action": "confirm"})
		if code != http.StatusOK {
			t.Fatalf("confirm normalized suggestion failed: code=%d out=%v", code, out)
		}
		starts := hub.callsOf(assistant.DeviceSessionStart)
		if len(starts) != 1 || starts[0].device != "worker" || starts[0].params["cwd"] != "/home/worker" {
			t.Fatalf("expected clean start on worker in /home/worker, got %+v", starts)
		}
	})

	t.Run("inbox_suggest hard rejects protected Space directories and preserves valid/continue cases", func(t *testing.T) {
		st := &failingReconcileStore{}
		hub := newCwdTestHub(devices,
			proto.Session{MachineID: "server", SessionID: "s-proc", Assistant: true, Status: proto.StatusIdle, Capabilities: &proto.SessionCapabilities{Read: true, Send: true}},
			proto.Session{MachineID: "server", SessionID: "ag-linked", Title: "Build helper", Cwd: "/work/app", Agent: "claude", Status: proto.StatusIdle, StartedByPersona: true, Capabilities: &proto.SessionCapabilities{Read: true, Send: true}},
		)
		const itemID = "lark:cwd:space-reject"
		seedOpenInboxItemForCwdTest(t, st, itemID, "turn-1", nil)
		svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: safeTestLogf(t)})

		for _, bad := range []string{"~/.persona/tracks/qa-notes", "~/.persona/tracks/qa-notes/scratch", "/home/tester/.persona/health", "/home/tester/.persona/health/reports"} {
			raw, _ := json.Marshal(map[string]any{"kind": "agent", "text": "Inspect logs", "cwd": bad, "processing_turn": "turn-1"})
			res := svc.Tool(ctx, assistant.ToolCall{MachineID: "server", SessionID: "s-proc", Name: "inbox_suggest", Arguments: raw})
			if !res.IsError || !strings.Contains(res.Content[0].Text, "protected Space") {
				t.Fatalf("space path %q should be hard-rejected, got %+v", bad, res)
			}
			if stored := readStoredInboxItem(t, st, itemID); stored.Suggestion != nil {
				t.Fatalf("rejected space suggestion must not persist a card: %+v", stored.Suggestion)
			}
		}

		// Continuing an existing linked Agent ignores cwd and is never falsely rejected.
		contRaw, _ := json.Marshal(map[string]any{
			"kind": "agent", "machine": "server", "session": "ag-linked",
			"cwd": "~/.persona/health", "text": "Continue build check", "processing_turn": "turn-1",
		})
		if res := svc.Tool(ctx, assistant.ToolCall{MachineID: "server", SessionID: "s-proc", Name: "inbox_suggest", Arguments: contRaw}); res.IsError {
			t.Fatalf("continuing existing session should ignore cwd: %+v", res)
		}

		// Valid project directory, permitted <space>/work/..., and omitted cwd pass without fallback notice.
		for _, okCwd := range []string{"/work/acme-repo", "/home/tester/.persona/tracks/qa-notes/work/job", ""} {
			raw, _ := json.Marshal(map[string]any{"kind": "agent", "text": "Analyze build logs in repo", "cwd": okCwd, "processing_turn": "turn-1"})
			res := svc.Tool(ctx, assistant.ToolCall{MachineID: "server", SessionID: "s-proc", Name: "inbox_suggest", Arguments: raw})
			if res.IsError {
				t.Fatalf("valid cwd %q failed: %+v", okCwd, res)
			}
			if strings.Contains(res.Content[0].Text, inboxreconcile.InboxSuggestCwdFallbackNotice) {
				t.Fatalf("valid cwd %q unexpectedly emitted fallback notice: %s", okCwd, res.Content[0].Text)
			}
			if stored := readStoredInboxItem(t, st, itemID); stored.Suggestion == nil || stored.Suggestion.Cwd != okCwd {
				t.Fatalf("valid cwd %q was mutated: %+v", okCwd, stored.Suggestion)
			}
		}
	})

	t.Run("legacy stored card with main assistant cwd confirms cleanly via fallback to ~", func(t *testing.T) {
		for _, legacyCwd := range []string{"~/.persona/assistant", "/home/tester/.persona/assistant/sub"} {
			t.Run(legacyCwd, func(t *testing.T) {
				st := &failingReconcileStore{}
				hub := newCwdTestHub(devices,
					proto.Session{MachineID: "server", SessionID: "s-proc", Assistant: true, Status: proto.StatusIdle, Capabilities: &proto.SessionCapabilities{Read: true, Send: true}},
				)
				const itemID = "lark:cwd:legacy-assistant"
				seedOpenInboxItemForCwdTest(t, st, itemID, "turn-1", map[string]any{
					"suggest_seq": 1,
					"suggestion": map[string]any{
						"version": 1,
						"kind":    assistant.SuggestAgent,
						"text":    "Inspect build logs from legacy card",
						"cwd":     legacyCwd,
						"at":      time.Now().UTC(),
					},
				})
				svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: safeTestLogf(t)})

				code, out := postInboxSuggestionHTTP(t, svc, itemID, map[string]any{"version": 1, "action": "confirm"})
				if code != http.StatusOK {
					t.Fatalf("legacy card with %q should silently fall back and start cleanly, got code=%d out=%v", legacyCwd, code, out)
				}
				starts := hub.callsOf(assistant.DeviceSessionStart)
				if len(starts) != 1 || starts[0].params["cwd"] != "/home/tester" {
					t.Fatalf("legacy card %q did not launch in default home /home/tester: %+v", legacyCwd, starts)
				}
			})
		}
	})

	t.Run("legacy card with protected Space cwd fails with 409, surfaces concrete reason in Handling.Error and retry prompt", func(t *testing.T) {
		st := &failingReconcileStore{}
		hub := newCwdTestHub(devices,
			proto.Session{MachineID: "server", SessionID: "s-proc", Assistant: true, Status: proto.StatusIdle, Capabilities: &proto.SessionCapabilities{Read: true, Send: true}},
		)
		const itemID = "lark:cwd:legacy-space-fail"
		seedOpenInboxItemForCwdTest(t, st, itemID, "turn-1", map[string]any{
			"chain":       []map[string]any{},
			"suggest_seq": 1,
			"suggestion": map[string]any{
				"version": 1,
				"kind":    assistant.SuggestAgent,
				"text":    "Inspect logs inside health space",
				"cwd":     "/home/tester/.persona/health",
				"at":      time.Now().UTC(),
			},
		})
		svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: safeTestLogf(t)})

		code, out := postInboxSuggestionHTTP(t, svc, itemID, map[string]any{"version": 1, "action": "confirm"})
		if code != http.StatusConflict {
			t.Fatalf("expected HTTP 409 for deterministic workspace refusal (never 502), got code=%d out=%v", code, out)
		}
		if out["code"] != "agent_assistant_workspace" || out["retryable"] != false || out["delivered"] != "none" || out["item"] == nil {
			t.Fatalf("unexpected structured refusal response: %v", out)
		}
		if starts := hub.callsOf(assistant.DeviceSessionStart); len(starts) != 0 {
			t.Fatalf("blocked space path must not start a session: %+v", starts)
		}
		stored := readStoredInboxItem(t, st, itemID)
		if stored.Handling == nil || stored.Handling.State != assistant.HandlingFailed {
			t.Fatalf("expected HandlingFailed, got %+v", stored.Handling)
		}
		wantDetail := i18n.T(i18n.En, "rpc-errors.agent_assistant_workspace")
		if !strings.Contains(stored.Handling.Error, wantDetail) {
			t.Fatalf("Handling.Error lost concrete refusal reason: got %q, want substring %q", stored.Handling.Error, wantDetail)
		}
		last := stored.Chain[len(stored.Chain)-1]
		if last.Kind != assistant.ChainFailed || !strings.Contains(last.Detail, wantDetail) {
			t.Fatalf("ChainFailed.Detail lost concrete refusal reason: %+v", last)
		}

		// User retries -> AI twin receives the concrete failure reason in its retry prompt instead of a blind generic message.
		retryCode, retryOut := postInboxRetryHTTP(t, svc, itemID)
		if retryCode != http.StatusOK {
			t.Fatalf("retry failed: code=%d out=%v", retryCode, retryOut)
		}
		wantRetryDetail := strings.TrimSuffix(wantDetail, ".")
		waitUntil(t, 5*time.Second, "retry prompt delivered with concrete reason", func() bool {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			for _, text := range hub.sentTexts {
				if strings.Contains(text, wantRetryDetail) {
					return true
				}
			}
			return false
		})
	})

	t.Run("uncontrolled raw launch error does not leak stderr, path, or token into Handling.Error", func(t *testing.T) {
		st := &failingReconcileStore{}
		hub := newCwdTestHub(devices,
			proto.Session{MachineID: "server", SessionID: "s-proc", Assistant: true, Status: proto.StatusIdle, Capabilities: &proto.SessionCapabilities{Read: true, Send: true}},
		)
		hub.setStartErr(errors.New("fork/exec /opt/private/runner: permission denied token=sk-secret-9999"))
		const itemID = "lark:cwd:raw-error"
		seedOpenInboxItemForCwdTest(t, st, itemID, "turn-1", map[string]any{
			"chain":       []map[string]any{},
			"suggest_seq": 1,
			"suggestion": map[string]any{
				"version": 1,
				"kind":    assistant.SuggestAgent,
				"text":    "Run analysis",
				"cwd":     "/work/acme-repo",
				"at":      time.Now().UTC(),
			},
		})
		svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: safeTestLogf(t)})

		code, _ := postInboxSuggestionHTTP(t, svc, itemID, map[string]any{"version": 1, "action": "confirm"})
		if code != http.StatusBadGateway {
			t.Fatalf("uncontrolled transport error should stay 502, got %d", code)
		}
		stored := readStoredInboxItem(t, st, itemID)
		wantGeneric := i18n.T(i18n.En, "assistant-inbox_chain.failed_agent")
		if stored.Handling == nil || stored.Handling.Error != wantGeneric {
			t.Fatalf("uncontrolled error must stay generic %q, got %+v", wantGeneric, stored.Handling)
		}
		if strings.Contains(stored.Handling.Error, "/opt/private") || strings.Contains(stored.Handling.Error, "sk-secret") {
			t.Fatalf("sensitive raw error leaked: %q", stored.Handling.Error)
		}
	})
}
