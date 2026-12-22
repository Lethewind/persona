package models

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type poolTestHostStub struct{ Host }

// PhysicalDeviceLayer is absent from this lightweight test host.
func (poolTestHostStub) PhysicalDeviceLayer() DeviceLayer { return nil }

type poolTestHost struct {
	poolTestHostStub
	*platformtest.FakeBase
}

type fakePurposePoolPort struct {
	nodePools map[string]proto.ExecutionPoolID
	apiPools  map[string]bool
	results   map[string]proto.ExecutionPoolResolveResult
}

func (f *fakePurposePoolPort) LookupNodePool(_ context.Context, idOrAlias string) (proto.ExecutionPoolID, error) {
	if f.apiPools[idOrAlias] {
		return "", i18n.Err("assistant-execution.err_pool_not_node", i18n.Args{"pool": idOrAlias})
	}
	if id, ok := f.nodePools[idOrAlias]; ok {
		return id, nil
	}
	return "", i18n.Err("assistant-execution.err_pool_not_found")
}

func (f *fakePurposePoolPort) ResolvePurposePool(_ context.Context, poolID, _ string) (proto.ExecutionPoolResolveResult, error) {
	if res, ok := f.results[poolID]; ok {
		return res, nil
	}
	return proto.ExecutionPoolResolveResult{}, i18n.Err("assistant-execution.err_pool_not_found")
}

func TestPurposePoolPatchInheritanceAndFallback(t *testing.T) {
	h := &poolTestHost{FakeBase: platformtest.NewBase(t)}
	c := New(h)
	ctx := context.Background()

	// 1. With execution-pools off (poolPort == nil), PurposeLaunchPool is empty and non-empty pool patches fail.
	if got := c.PurposeLaunchPool(ctx, PurposeMain); got != "" {
		t.Fatalf("with pools off, PurposeLaunchPool = %q, want empty", got)
	}
	if _, err := c.patchPurposePool(ctx, PurposeMain, json.RawMessage(`"chat"`)); err == nil {
		t.Fatal("expected pool patch to fail when pools are off")
	}

	// 2. Wire opt-in pool port and verify validation.
	port := &fakePurposePoolPort{
		nodePools: map[string]proto.ExecutionPoolID{"chat": "chat", "coding": "coding"},
		apiPools:  map[string]bool{"fast": true},
		results: map[string]proto.ExecutionPoolResolveResult{
			"chat": {
				PoolID:         "chat",
				Kind:           proto.ExecutionPoolNode,
				Launcher:       "gw-codex",
				Spec:           proto.ExecutionSpec{Model: "m1", Effort: "high"},
				PermissionMode: proto.ModePlan,
				Verdict:        proto.CombinationVerdict{Level: proto.CombinationAllowed},
			},
			"blocked": {
				PoolID:  "blocked",
				Kind:    proto.ExecutionPoolNode,
				Verdict: proto.CombinationVerdict{Level: proto.CombinationBlocked},
			},
		},
	}
	c.SetPoolPort(port)

	if _, err := c.patchPurposePool(ctx, PurposeMain, json.RawMessage(`"fast"`)); err == nil {
		t.Fatal("expected API pool on main chat to be rejected")
	}
	if _, err := c.patchPurposePool(ctx, "kb", json.RawMessage(`"chat"`)); err == nil {
		t.Fatal("expected pool on non-pool purpose kb to be rejected")
	}
	chatID, err := c.patchPurposePool(ctx, PurposeMain, json.RawMessage(`"chat"`))
	if err != nil || chatID == nil || *chatID != "chat" {
		t.Fatalf("patchPurposePool(chat) = %v, %v", chatID, err)
	}

	// 3. Persist pool on assistant.main; non-pool WriteModelRecord preserves it.
	if err := c.WriteModelRecord(ctx, PurposeMain, 0, assistantwire.ModelBinding{Provider: "launcher.claude"}, nil, false, chatID); err != nil {
		t.Fatalf("WriteModelRecord(main, pool): %v", err)
	}
	if err := c.WriteModelRecord(ctx, PurposeMain, 1, assistantwire.ModelBinding{Provider: "launcher.claude", Model: "m-fallback"}, nil, false); err != nil {
		t.Fatalf("WriteModelRecord(main, model-only): %v", err)
	}
	rec, err := c.ModelRecord(ctx, PurposeMain)
	if err != nil || rec.Pool != "chat" {
		t.Fatalf("expected pool to survive non-pool write, got rec=%+v err=%v", rec, err)
	}

	// 4. Inheritance: agent.new, assistant.supervise, inbox.agent, and lark.agent follow assistant.main.
	for _, id := range []string{PurposeMain, "agent.new", PurposeSupervise, PurposeAgent, PurposeLarkAgent} {
		if got := c.PurposeLaunchPool(ctx, id); got != "chat" {
			t.Errorf("PurposeLaunchPool(%s) = %q, want chat", id, got)
		}
	}

	// An explicit model binding on a child purpose stops pool inheritance.
	if err := c.WriteModelRecord(ctx, PurposeLarkAgent, 0, assistantwire.ModelBinding{Provider: "launcher.claude"}, nil, false); err != nil {
		t.Fatalf("WriteModelRecord(lark.agent): %v", err)
	}
	if got := c.PurposeLaunchPool(ctx, PurposeLarkAgent); got != "" {
		t.Fatalf("PurposeLaunchPool(lark.agent) with explicit override = %q, want empty", got)
	}

	// 5. purposePoolBinding resolves the pool into launch settings, and falls back when blocked.
	b, ok := c.purposePoolBinding(ctx, ModelPurpose{ID: PurposeMain})
	if !ok || b.Provider != "launcher.gw-codex" || b.Model != "m1" || b.Effort != "high" || b.PermissionMode != proto.ModePlan {
		t.Fatalf("purposePoolBinding(main) = %+v, %v", b, ok)
	}

	// Clearing the pool with null leaves the model binding intact.
	cleared, err := c.patchPurposePool(ctx, PurposeMain, json.RawMessage(`null`))
	if err != nil || cleared == nil || *cleared != "" {
		t.Fatalf("patchPurposePool(null) = %v, %v", cleared, err)
	}
	if err := c.WriteModelRecord(ctx, PurposeMain, 2, rec.Binding, nil, false, cleared); err != nil {
		t.Fatalf("WriteModelRecord(clear pool): %v", err)
	}
	if got := c.PurposeLaunchPool(ctx, PurposeMain); got != "" {
		t.Fatalf("after clear, PurposeLaunchPool(main) = %q, want empty", got)
	}
}
