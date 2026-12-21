package agentdesc_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/agentdesc"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestWireForLauncherReconcilesFirstMessage checks the per-launcher
// first-message fact against the Codex family default. codex-app is a Codex
// family launcher that seeds a chat only once it has a first message (its
// new-chat path rejects an empty prompt with codex_needs_prompt), so its
// projection must not advertise first_message_direct_start even though the
// shared Codex descriptor does. A normal prompt-optional Codex keeps the bit.
func TestWireForLauncherReconcilesFirstMessage(t *testing.T) {
	codexApp := proto.Launcher{Name: "codex-app", Source: "codex_app", Agent: "codex", DisplayName: "Codex App"}
	gotApp := agentdesc.WireForLauncher(codexApp)
	if gotApp == nil || gotApp.Behaviors == nil {
		t.Fatalf("codex-app wire = %+v, want a behaviors block", gotApp)
	}
	if gotApp.Family != proto.DriverFamilyCodex {
		t.Fatalf("codex-app family = %q, want codex", gotApp.Family)
	}
	if gotApp.Behaviors.FirstMessageDirectStart {
		t.Fatalf("codex-app must not advertise first_message_direct_start: %+v", gotApp.Behaviors)
	}

	// The ordinary shell/PATH Codex declares PromptOptional and keeps the bit.
	codex := proto.Launcher{Name: "codex", Agent: "codex", PromptOptional: true}
	gotCodex := agentdesc.WireForLauncher(codex)
	if gotCodex == nil || gotCodex.Behaviors == nil || !gotCodex.Behaviors.FirstMessageDirectStart {
		t.Fatalf("prompt-optional codex must keep first_message_direct_start: %+v", gotCodex)
	}

	// A Codex launcher that omits PromptOptional is treated as requiring the
	// first message (the field's documented historical default).
	bareCodex := proto.Launcher{Name: "codex", Agent: "codex"}
	if w := agentdesc.WireForLauncher(bareCodex); w == nil || w.Behaviors == nil || w.Behaviors.FirstMessageDirectStart {
		t.Fatalf("codex without PromptOptional must clear the bit: %+v", w)
	}

	// Non-Codex families never carry the bit; the override is Codex-only.
	for _, l := range []proto.Launcher{{Name: "claude"}, {Name: "traex", Agent: "traex"}, {Name: "agy", Agent: "agy"}} {
		if w := agentdesc.WireForLauncher(l); w != nil && w.Behaviors != nil && w.Behaviors.FirstMessageDirectStart {
			t.Errorf("%s must not set first_message_direct_start: %+v", l.Name, w.Behaviors)
		}
	}

	// An unknown family stays Driver-less, exactly like WireForFamily.
	if w := agentdesc.WireForLauncher(proto.Launcher{Name: "totally-unknown"}); w != nil {
		t.Fatalf("unknown launcher must project nil driver, got %+v", w)
	}
}

// TestWireForLauncherDoesNotPolluteFamilyDescriptor pins the copy boundary:
// clearing the bit on codex-app's projection must not change the shared Codex
// family projection or the stored descriptor that later launchers receive.
func TestWireForLauncherDoesNotPolluteFamilyDescriptor(t *testing.T) {
	_ = agentdesc.WireForLauncher(proto.Launcher{Name: "codex-app", Agent: "codex"})

	familyWire := agentdesc.WireForFamily("codex")
	if familyWire == nil || familyWire.Behaviors == nil || !familyWire.Behaviors.FirstMessageDirectStart {
		t.Fatalf("shared codex family wire lost the bit after codex-app projection: %+v", familyWire)
	}
	desc, ok := agentdesc.DescriptorForFamily("codex")
	if !ok || !desc.Behaviors.FirstMessageDirectStart {
		t.Fatalf("stored codex descriptor lost the bit: ok=%v desc=%+v", ok, desc.Behaviors)
	}

	// A later ordinary Codex projection is still true.
	later := agentdesc.WireForLauncher(proto.Launcher{Name: "codex", Agent: "codex", PromptOptional: true})
	if later == nil || later.Behaviors == nil || !later.Behaviors.FirstMessageDirectStart {
		t.Fatalf("later codex projection must keep the bit: %+v", later)
	}
}
