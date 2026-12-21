package approvaldurable

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the component's Host in its tests: the platform's fake, whether the hub keeps the settings of prepared
// cards (not unless a test says so), a waiting window, and what the component asked of the rest of the assistant,
// kept in the order it asked.
type fakeHost struct {
	*platformtest.FakeBase
	hubKeeps     bool
	window       time.Duration
	live         map[string]time.Time
	journal      bool
	recordEndErr error
	asked        []string
}

var _ Host = (*fakeHost)(nil)

func newFakeHost(t *testing.T) *fakeHost {
	return &fakeHost{FakeBase: platformtest.NewBase(t), live: map[string]time.Time{}}
}

func (h *fakeHost) ApplyHubSetting(_ context.Context, interactionID string, _ proto.Resolution) (string, error) {
	h.asked = append(h.asked, "hub apply "+interactionID)
	return "applied", nil
}

func (h *fakeHost) ApplyOwnSetting(_ context.Context, call assistantwire.ToolCall, action, key string, value json.RawMessage, lang, proposal, expectedDigest string) (string, error) {
	h.asked = append(h.asked, "own "+call.MachineID+"/"+call.SessionID+" "+action+" "+key+"="+string(value)+" "+lang+" "+proposal+" "+expectedDigest)
	return "ok", nil
}

func (h *fakeHost) ApprovalWaitingWindow() time.Duration { return h.window }

func (h *fakeHost) BatchSettingsHooks(assistantwire.ToolCall) settings.BatchHooks {
	return settings.BatchHooks{}
}

func (h *fakeHost) DiscardHubSetting(_ context.Context, interactionID, status string) {
	h.asked = append(h.asked, "hub discard "+interactionID+" "+status)
}

func (h *fakeHost) DiscardMessageSend(_ context.Context, d approvalops.Durable, status string) {
	h.asked = append(h.asked, "discard send "+d.InteractionID()+" "+status)
}

func (h *fakeHost) ExecuteExternalSources(context.Context, approvalops.Durable, proto.Resolution) (string, error) {
	h.asked = append(h.asked, "external sources")
	return "", nil
}

func (h *fakeHost) ExecuteMessageSend(_ context.Context, d approvalops.Durable, _ proto.Resolution) (string, error) {
	h.asked = append(h.asked, "send "+d.MachineID()+"/"+d.SessionID()+" "+d.InteractionID())
	return `{"sent":true}`, nil
}

func (h *fakeHost) ExecuteRepositoryAdd(context.Context, approvalops.Durable, proto.Resolution) (string, error) {
	h.asked = append(h.asked, "repository")
	return "", nil
}

func (h *fakeHost) FinishJournal(_ context.Context, ix proto.Interaction, status, _ string, finalized bool) {
	h.asked = append(h.asked, "journal "+ix.ID+" "+status+" "+map[bool]string{true: "finalized", false: "open"}[finalized])
}

func (h *fakeHost) HasApprovalJournal(context.Context, proto.Interaction) (bool, error) {
	return h.journal, nil
}

func (h *fakeHost) HistoryTimeout() time.Duration { return time.Second }

func (h *fakeHost) HubKeepsSettings() bool { return h.hubKeeps }

func (h *fakeHost) LivePreparedCreatedAt(id string) (time.Time, bool) {
	at, ok := h.live[id]
	return at, ok
}

func (h *fakeHost) RecordEnd(ix proto.Interaction, status string, _ *proto.Resolution) error {
	h.asked = append(h.asked, "end "+ix.ID+" "+status)
	return nil
}

func (h *fakeHost) RecordEndBy(ix proto.Interaction, status, by string, _ *proto.Resolution) error {
	h.asked = append(h.asked, "end "+ix.ID+" "+status+" by "+by)
	return h.recordEndErr
}

func (h *fakeHost) RestoresItself(ix proto.Interaction) bool { return ix.ToolName == "restores_itself" }

func (h *fakeHost) TellResolved(done assistantwire.FleetResolved) {
	h.asked = append(h.asked, "resolved "+string(done.ID))
}

// extensions are the extensions' tools when they execute a durable approval themselves (extmgr.Manager).
type extensions struct{}

func (extensions) ExecuteDurableApproval(context.Context, approvalops.Durable, proto.Resolution) (string, error) {
	return "extension", nil
}

// The component is made from a Host alone. Its executors are its own families' and the Host's; the hub's settings
// have one only on a hub that keeps them, and the extensions' families only while the extensions execute them.
func TestNewTakesNoService(t *testing.T) {
	plain := New(newFakeHost(t))
	for _, family := range []string{
		approvalops.FamilyAssistantSetting,
		approvalops.FamilyExternalSources,
		approvalops.FamilyRepositoryAdd,
		approvalops.FamilyMessageSend,
	} {
		if !plain.hasPreparedExecutor(family) {
			t.Errorf("no executor for %s", family)
		}
	}
	if plain.hasPreparedExecutor(approvalops.FamilyHubSetting) {
		t.Error("a hub that keeps no settings has an executor for them")
	}
	if !New(&fakeHost{FakeBase: platformtest.NewBase(t), hubKeeps: true}).hasPreparedExecutor(approvalops.FamilyHubSetting) {
		t.Error("no executor for the settings a hub keeps")
	}

	extFamilies := []string{approvalops.FamilyExtConnector, approvalops.FamilyExtSetting, approvalops.FamilyExtSubscription}
	c := New(newFakeHost(t))
	c.SetExtensions(extensions{})
	for _, family := range extFamilies {
		entry, ok := c.preparedExecutorFor(family)
		if !ok {
			t.Fatalf("no executor for %s with the extensions on", family)
		}
		if got, _ := entry.execute(context.Background(), approvalops.Durable{}, proto.Resolution{}); got != "extension" {
			t.Fatalf("%s executed by %q, want the extensions", family, got)
		}
	}
	c.SetExtensions(nil)
	for _, family := range extFamilies {
		if c.hasPreparedExecutor(family) {
			t.Errorf("an executor for %s with the extensions off", family)
		}
	}
	if !c.hasPreparedExecutor(approvalops.FamilyMessageSend) {
		t.Error("turning the extensions off dropped an own family's executor")
	}
}
