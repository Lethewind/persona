//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
)

// kb_update remains allowed for OriginInbox without popping an approval card, and continues enforcing its synchronous
// sensitivity check (kbWriteCheckOf) when sensitive information is present.
func TestInboxKBUpdateAllowedWithSensitivityCheckNoCard(t *testing.T) {
	h, _, it := handledHub(t)
	h.Service.knowledge = newKnowledge(h.Service, &knowledge.Options{Dir: t.TempDir()})
	h.f.mu.Lock()
	h.f.hello.KB = &KBSettings{}
	h.f.mu.Unlock()
	t.Cleanup(h.Service.knowledge.End)
	h.Service.originSet(t.Context(), "server", "s1", OriginInbox, it.ID, "")

	// 1. Ordinary conclusion succeeds directly with 0 approval cards.
	res := h.Service.mcpCallWithOrigin(
		t.Context(), "server", "s1", "kb_update",
		json.RawMessage(`{"kind":"projects","id":"alpha","log":"Moved Friday review to Monday."}`),
		true, OriginInbox,
	)
	if res.IsError || !strings.Contains(toolText(res), "Saved projects/alpha.") {
		t.Fatalf("OriginInbox kb_update failed: %+v", res)
	}
	if cards := len(h.Service.pendingInteractions()); cards != 0 {
		t.Fatalf("OriginInbox kb_update popped %d approval card(s), want 0", cards)
	}

	// 2. Sensitive topic content (tagged health by info.tag) from main space is allowed and marked with sensitive
	// metadata for use-side gating, while plaintext credentials are refused synchronously with 0 approval cards.
	h.Service.noInfoTag = false
	h.f.fakeModel(t)
	h.f.mu.Lock()
	h.f.infoTag = `{"categories":["health"]}`
	h.f.mu.Unlock()
	sensRes := h.Service.mcpCallWithOrigin(t.Context(), "server", "s1", "kb_update",
		json.RawMessage(`{"kind":"projects","id":"alpha","log":"Private medical lab result."}`), true, OriginInbox)
	if sensRes.IsError || !strings.Contains(toolText(sensRes), "Marked sensitive categories: health.") {
		t.Fatalf("expected topic-sensitive kb_update to save with metadata, got: %+v", sensRes)
	}
	// Third-party extension without a health grant cannot read or search the newly marked sensitive project.
	if _, ok, err := h.Service.knowledge.Request(t.Context(), "kb.get", json.RawMessage(`{"kind":"projects","id":"alpha"}`)); !ok || err == nil {
		t.Fatalf("ungranted extension kb.get on sensitive project = (ok=%v, err=%v), want error", ok, err)
	}
	if out, ok, err := h.Service.knowledge.Request(t.Context(), "kb.search", json.RawMessage(`{"query":"medical lab"}`)); !ok || err != nil || strings.Contains(fmt.Sprint(out), "alpha") {
		t.Fatalf("ungranted extension kb.search leaked sensitive project: ok=%v err=%v out=%+v", ok, err, out)
	}
	// Tagging timeout/failure fails closed on kb_update with observable categories: unknown and nothing saved.
	h.f.mu.Lock()
	h.f.infoTagFails = true
	h.f.mu.Unlock()
	toRes := h.Service.mcpCallWithOrigin(t.Context(), "server", "s1", "kb_update",
		json.RawMessage(`{"kind":"projects","id":"beta","log":"Untagged fallback write."}`), true, OriginInbox)
	if !toRes.IsError || !strings.Contains(toolText(toRes), "scene: kb_write") || !strings.Contains(toolText(toRes), "categories: unknown") ||
		!strings.Contains(toolText(toRes), "category tagging model failed") || !strings.Contains(toolText(toRes), "retry later") {
		t.Fatalf("expected info.tag failure to fail closed with observable unknown category, got: %+v", toRes)
	}
	h.f.mu.Lock()
	h.f.infoTagFails = false
	h.f.infoTagModelDelay = 300 * time.Millisecond
	h.f.mu.Unlock()
	shorten(t, &infoTagExitTimeout, 50*time.Millisecond)
	timedOut := h.Service.mcpCallWithOrigin(t.Context(), "server", "s1", "kb_update",
		json.RawMessage(`{"kind":"projects","id":"delta","log":"Delayed tagging."}`), true, OriginInbox)
	if !timedOut.IsError || !strings.Contains(toolText(timedOut), "category tagging timed out") ||
		!strings.Contains(toolText(timedOut), "Nothing was saved. You can retry later.") {
		t.Fatalf("expected retryable tagging timeout, got: %+v", timedOut)
	}
	engine, err := h.Service.knowledge.Get(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if engine.FindProject("beta") != nil || engine.FindProject("delta") != nil {
		t.Fatal("a failed tagging check saved a project")
	}
	h.f.mu.Lock()
	h.f.infoTagModelDelay = 0
	h.f.hello.Models.AI.ViaMachine, h.f.hello.Models.AI.RunLauncher = "server", "claude"
	h.f.mu.Unlock()
	if cliRes := h.Service.mcpCallWithOrigin(t.Context(), "server", "s1", "kb_update",
		json.RawMessage(`{"kind":"projects","id":"gamma","log":"Main-space CLI launcher routine note."}`), true, OriginInbox); cliRes.IsError || !strings.Contains(toolText(cliRes), "Saved projects/gamma.") {
		t.Fatalf("expected main-space CLI launcher kb_update to succeed via CategoryState fallback, got: %+v", cliRes)
	}
	credRes := h.Service.mcpCallWithOrigin(t.Context(), "server", "s1", "kb_update",
		json.RawMessage(`{"kind":"projects","id":"alpha","log":"api_key=`+"sk-"+`proj-synthetic0123456789abcdef"}`), true, OriginInbox)
	if !credRes.IsError || !strings.Contains(toolText(credRes), "plaintext credentials") || !strings.Contains(toolText(credRes), "api_token") {
		t.Fatalf("expected credential guard to refuse plaintext credential kb_update, got: %+v", credRes)
	}
	if cards := len(h.Service.pendingInteractions()); cards != 0 {
		t.Fatalf("kb_update popped %d approval card(s), want 0", cards)
	}
}
