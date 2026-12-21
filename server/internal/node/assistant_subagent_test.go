//go:build !node_shard || node_assistant

package node

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRuntimeAssistantSubagentNormalizationRoutingAndHistory(t *testing.T) {
	n, _ := runtimeNode(t)
	assistantDir := identity.AssistantDir(n.home)
	codingDir := filepath.Join(n.home, "repo")
	now := time.Now().UTC().Add(-time.Minute)

	parentID := "agy2-562521e5-2971-4398-b69a-bffa0161fee4"
	newSubID := "agy2-719f3790-4d46-4486-86e1-9d688aad8ae5"
	oldSubID := "agy2-09b453a0-124e-45c2-8d4f-9c8dd270452f"
	codingIntroID := "agy2-11111111-2222-4333-8444-555555555555"

	hello := assistantRuntimeHello()
	caps := hello["caps"].(map[string]any)
	caps["history"] = true
	caps["rename"] = true
	caps["rewind"] = true
	caps["fork"] = true

	rawParent := proto.Session{
		SessionID: parentID, Cwd: assistantDir, Title: "Guide", Status: proto.StatusIdle,
		StartedByPersona: true, UpdatedAt: now,
	}
	rawNewSub := proto.Session{
		SessionID: newSubID, Cwd: assistantDir, Title: "assistant", Status: proto.StatusDone,
		IsSubagent: true, ParentSessionID: parentID, UpdatedAt: now,
	}
	rawNewSub.SetAgentIntroduced(true)
	// Simulate an un-restarted older Antigravity companion: emits agent_introduced=true
	// and started_by_persona=false in ~/.persona/assistant without is_subagent or parent_session_id.
	rawOldSub := proto.Session{
		SessionID: oldSubID, Cwd: assistantDir, Title: "assistant", Status: proto.StatusDone,
		UpdatedAt: now,
	}
	rawOldSub.SetAgentIntroduced(true)
	// Normal non-assistant coding Agent with agent_introduced=true (#19545): must NOT be turned into is_subagent.
	rawCodingIntro := proto.Session{
		SessionID: codingIntroID, Cwd: codingDir, Title: "worker", Status: proto.StatusDone,
		UpdatedAt: now,
	}
	rawCodingIntro.SetAgentIntroduced(true)

	host := dialRuntime(t, n, hello)
	host.mu.Lock()
	host.answer = historyRuntime([]map[string]any{
		{
			"session_id": parentID, "cwd": assistantDir, "title": "Guide",
			"status": "offline", "assistant": true, "updated_at": now.Format(time.RFC3339Nano),
		},
		{
			"session_id": newSubID, "cwd": assistantDir, "title": "assistant",
			"status": "offline", "agent_introduced": true, "is_subagent": true,
			"parent_session_id": parentID, "updated_at": now.Format(time.RFC3339Nano),
		},
		{
			// Even if an older companion wrongly set assistant:true alongside agent_introduced:true,
			// the node must reject it from assistant history.
			"session_id": oldSubID, "cwd": assistantDir, "title": "assistant",
			"status": "offline", "assistant": true, "agent_introduced": true,
			"updated_at": now.Format(time.RFC3339Nano),
		},
	})
	host.mu.Unlock()

	if err := host.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []proto.Session{rawParent, rawNewSub, rawOldSub, rawCodingIntro},
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "runtime sessions normalized", func() bool { return len(n.runtimes.appendSessions(nil)) == 4 })

	sessions := listed(t, n)

	// 1. Legitimate assistant parent remains assistant-routable and non-subagent.
	p := sessions[parentID]
	if p.IsSubagent || p.AgentIntroduced() || !p.StartedByPersona {
		t.Fatalf("parent normalized unexpectedly: %+v", p)
	}
	if ok, _ := n.assistantSessionRoute(parentID, nil); !ok {
		t.Fatal("legitimate assistant conversation must pass assistantSessionRoute")
	}

	// 2. New-companion subagent preserves is_subagent + parent_session_id and is rejected by assistantSessionRoute.
	ns := sessions[newSubID]
	if !ns.IsSubagent || ns.ParentSessionID != parentID || !ns.AgentIntroduced() {
		t.Fatalf("new-companion subagent normalized unexpectedly: %+v", ns)
	}
	if ns.Capabilities == nil || ns.Capabilities.Fork || (ns.Capabilities.Rename != nil && *ns.Capabilities.Rename) {
		t.Fatalf("subagent should disable top-level fork/rename capabilities: %+v", ns.Capabilities)
	}
	if ok, _ := n.assistantSessionRoute(newSubID, nil); ok {
		t.Fatal("new-companion subagent must not pass assistantSessionRoute")
	}

	// 3. Old-companion fallback: normalized to is_subagent=true, capabilities restricted, rejected by assistantSessionRoute.
	osRow := sessions[oldSubID]
	if !osRow.IsSubagent || !osRow.AgentIntroduced() || osRow.StartedByPersona {
		t.Fatalf("old-companion assistant subagent must normalize to is_subagent=true: %+v", osRow)
	}
	if osRow.Capabilities == nil || osRow.Capabilities.Fork || (osRow.Capabilities.Rename != nil && *osRow.Capabilities.Rename) {
		t.Fatalf("old-companion subagent should disable top-level fork/rename capabilities: %+v", osRow.Capabilities)
	}
	if ok, _ := n.assistantSessionRoute(oldSubID, nil); ok {
		t.Fatal("old-companion assistant subagent must not pass assistantSessionRoute")
	}

	// 4. Normal non-assistant coding Agent with agent_introduced=true keeps #19545 contract (IsSubagent stays false).
	ci := sessions[codingIntroID]
	if ci.IsSubagent || !ci.AgentIntroduced() {
		t.Fatalf("non-assistant coding Agent must preserve #19545 agent_introduced without forcing is_subagent: %+v", ci)
	}

	// 5. Assistant history window (sessions.history?assistant=true) returns only the legitimate parent.
	ans := historyCall(t, n, map[string]any{
		"assistant": true,
		"since":     now.Add(-24 * time.Hour).Format(time.RFC3339Nano),
		"limit":     50,
	})
	if len(ans.Rows) != 1 || ans.Rows[0].Session.SessionID != parentID {
		t.Fatalf("assistant history leaked subagents or dropped parent: %+v", ans.Rows)
	}
}
