package node

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestRuntimeLauncherReportsVerifiedSupervisionChannel(t *testing.T) {
	h := &runtimeConn{}
	h.hello.Runtime, h.hello.Launcher = "opencode", "oc"
	h.hello.Caps.Assistant = true
	h.hello.Caps.SupervisionPolicy = false
	l := runtimeLauncher{Name: "oc"}
	if got := h.formLauncherLocked(l); !got.Assistant || got.SupervisionPolicy {
		t.Fatalf("failed probe: %+v", got)
	}
	h.hello.Caps.SupervisionPolicy = true
	if got := h.formLauncherLocked(l); !got.SupervisionPolicy {
		t.Fatalf("verified channel absent: %+v", got)
	}
	if got := h.formLauncherLocked(runtimeLauncher{Name: "ordinary"}); got.Assistant || got.SupervisionPolicy {
		t.Fatalf("secondary launcher inherited role: %+v", got)
	}
	h.hello.Caps.Assistant = false
	if got := h.formLauncherLocked(l); got.SupervisionPolicy {
		t.Fatalf("non-assistant inherited channel: %+v", got)
	}
}

func TestSupervisionRefusalListsSnapshotWithoutStartingDiscovery(t *testing.T) {
	launcherCache.Lock()
	oldAt, oldList := launcherCache.at, launcherCache.list
	launcherCache.at, launcherCache.list = time.Time{}, []proto.Launcher{{Name: "local-cc", Source: "zshrc"}, {Name: "grok", Source: "grok", Assistant: true}}
	launcherCache.Unlock()
	t.Cleanup(func() {
		launcherCache.Lock()
		launcherCache.at, launcherCache.list = oldAt, oldList
		launcherCache.Unlock()
	})
	n := &Node{}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		err := n.supervisionRuntimeRefusal(i18n.With(context.Background(), lang)).(*rpc.Error)
		var data struct {
			Launchers []string `json:"launchers"`
			Delivered string   `json:"delivered"`
		}
		if json.Unmarshal(err.Data, &data) != nil || data.Delivered != "none" || len(data.Launchers) != 1 || data.Launchers[0] != "local-cc" || !strings.Contains(err.Message, "local-cc") || strings.Contains(err.Message, "{") {
			t.Fatalf("%s: %v %s", lang, err, err.Data)
		}
	}
}

func TestRuntimeSupervisionRefusalPreservesDeliveryEvidence(t *testing.T) {
	n := &Node{}
	for _, code := range []string{"assistant_supervision_runtime", "assistant_supervision_account"} {
		for _, evidence := range []string{`{}`, `{"delivered":"unknown","retryable":false}`, `{"delivered":"none"}`} {
			original := &rpc.Error{Code: code, Message: "runtime diagnostic", Data: json.RawMessage(evidence)}
			got := n.localizeSupervisionRefusal(i18n.With(context.Background(), i18n.Ja), original).(*rpc.Error)
			var before, after map[string]any
			_ = json.Unmarshal(original.Data, &before)
			_ = json.Unmarshal(got.Data, &after)
			if got.Code != code || after["delivered"] != before["delivered"] || after["retryable"] != before["retryable"] {
				t.Fatalf("changed delivery evidence: %s -> %s", original.Data, got.Data)
			}
			if got.Message == original.Message || strings.Contains(got.Message, "{") {
				t.Fatalf("not localized: %v", got)
			}
		}
	}
}

func TestRuntimeLauncherInboxPolicyGating(t *testing.T) {
	base := func() *runtimeConn {
		h := &runtimeConn{builtinAgy: true}
		h.hello.Runtime = agyRuntimeID
		h.hello.Agent = agyAgent
		h.hello.Launcher = agyAgent
		h.hello.Caps.Assistant = true
		h.hello.Caps.InboxPolicy = true
		h.hello.Caps.AssistantEnvironment = true
		h.hello.Caps.RemoteAgent = false
		return h
	}
	l := runtimeLauncher{Name: agyAgent, Agent: agyAgent}
	if h := base(); !h.inboxPolicy() {
		t.Fatal("verified built-in agy with full caps failed inboxPolicy()")
	}
	if (*runtimeConn)(nil).inboxPolicy() {
		t.Fatal("nil runtimeConn unexpectedly satisfied inboxPolicy()")
	}
	if got := base().formLauncherLocked(l); !got.BuiltinCompanion || !got.Assistant || !got.InboxPolicy {
		t.Fatalf("verified built-in agy with full caps did not advertise InboxPolicy: %+v", got)
	}
	for _, tc := range []struct {
		name             string
		mutate           func(*runtimeConn)
		target           runtimeLauncher
		wantConnInboxCap bool
	}{
		{"not builtin companion", func(h *runtimeConn) { h.builtinAgy = false }, l, false},
		{"daemon connection", func(h *runtimeConn) { h.daemon = "remote-daemon" }, l, false},
		{"non-agy runtime", func(h *runtimeConn) { h.hello.Runtime = "opencode" }, l, false},
		{"non-assistant cap", func(h *runtimeConn) { h.hello.Caps.Assistant = false }, l, false},
		{"secondary launcher", func(h *runtimeConn) {}, runtimeLauncher{Name: "other", Agent: agyAgent}, true},
		{"missing inbox_policy cap", func(h *runtimeConn) { h.hello.Caps.InboxPolicy = false }, l, false},
		{"missing assistant_environment cap", func(h *runtimeConn) { h.hello.Caps.AssistantEnvironment = false }, l, false},
		{"remote_agent cap", func(h *runtimeConn) { h.hello.Caps.RemoteAgent = true }, l, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := base()
			tc.mutate(h)
			if got := h.inboxPolicy(); got != tc.wantConnInboxCap {
				t.Fatalf("%s: inboxPolicy() = %v, want %v", tc.name, got, tc.wantConnInboxCap)
			}
			if got := h.formLauncherLocked(tc.target); got.InboxPolicy {
				t.Fatalf("%s unexpectedly advertised InboxPolicy: %+v", tc.name, got)
			}
		})
	}
}

func TestNodeAssistantInboxRuntimeReturnsLauncherIncompatible(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	host := dialRuntime(t, n, assistantRuntimeHello())
	called := false
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		called = true
		return map[string]any{"ok": true}, nil
	}
	_, err := n.assistantSend(context.Background(), "", filepath.Join(n.home, ".persona", "assistant"), "dsh", "Inbox fixture", nil, proto.ModeDefault, "", modelExecution{Origin: originInbox, OriginKnown: true})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodeLauncherIncompatible {
		t.Fatalf("runtime inbox refusal = %v, want CodeLauncherIncompatible", err)
	}
	var data map[string]any
	if err := json.Unmarshal(re.Data, &data); err != nil {
		t.Fatalf("refusal data %s: %v", re.Data, err)
	}
	if data["delivered"] != deliveredNone || data["retryable"] != false || data["reason"] != "inbox_launcher_unsupported" {
		t.Fatalf("unexpected runtime inbox refusal data: %+v", data)
	}
	if called {
		t.Fatal("refused runtime inbox start unexpectedly invoked runtime")
	}
}
