package hub

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestChannelProxyPreserveFromConnectedAssistantManager(t *testing.T) {
	if slices.Contains(proto.Features, assistantwire.CapabilityChannelProxyPreserve) {
		t.Fatal("channel proxy preservation must not be a static Hub proto feature")
	}
	h := newTestHub(t)
	connectAssistant(t, h, &platformtest.MemStore{})
	if !slices.Contains(h.hello().Features, assistantwire.CapabilityChannelProxyPreserve) {
		t.Fatal("the connected current assistant did not advertise channel proxy preservation")
	}
}

func TestChannelProxyPreserveFollowsLiveDefaultManager(t *testing.T) {
	h := newTestHub(t)
	store := newMemManagerStore()
	h.bus.idents = store
	const legacy, capable = "manager-legacy", "manager-capable"
	for _, id := range []string{legacy, capable} {
		store.byID[id] = db.BusIdentity{ID: id, Role: bus.RoleManager}
	}
	if err := store.PutSetting(t.Context(), managerDefaultKey, legacy); err != nil {
		t.Fatal(err)
	}
	h.ownersChanged()

	// The built-in assistant and an extension may be new, and the old default may even echo the name in its ordinary
	// features. None of those is the execution-channel owner's capability announcement.
	h.keepExtReport("extension", &extwire.Report{Features: []string{assistantwire.CapabilityChannelProxyPreserve}})
	h.bus.mu.Lock()
	h.bus.current = map[string]*busConn{
		assistantwire.AssistantID: {presence: busPresence{
			ID:           assistantwire.AssistantID,
			Capabilities: []string{assistantwire.CapabilityChannelProxyPreserve},
			Features:     []string{assistantwire.CapabilityChannelProxyPreserve},
		}},
		legacy: {presence: busPresence{
			ID:       legacy,
			Features: []string{assistantwire.CapabilityChannelProxyPreserve},
		}},
		capable: {presence: busPresence{
			ID:           capable,
			Capabilities: []string{assistantwire.CapabilityChannelProxyPreserve},
			Features:     []string{assistantwire.CapabilityChannelProxyPreserve},
		}},
	}
	h.bus.mu.Unlock()
	if got := h.hello().Features; slices.Contains(got, assistantwire.CapabilityChannelProxyPreserve) {
		t.Fatalf("an old default manager or a non-manager source enabled the feature: %v", got)
	}

	h.bus.mu.Lock()
	h.bus.current[legacy].presence.Capabilities = []string{assistantwire.CapabilityChannelProxyPreserve}
	h.bus.mu.Unlock()
	if got := h.hello().Features; !slices.Contains(got, assistantwire.CapabilityChannelProxyPreserve) {
		t.Fatalf("the live default manager's capability was not passed through: %v", got)
	}

	if err := store.PutSetting(t.Context(), managerDefaultKey, capable); err != nil {
		t.Fatal(err)
	}
	h.ownersChanged()
	if got := h.hello().Features; !slices.Contains(got, assistantwire.CapabilityChannelProxyPreserve) {
		t.Fatalf("the new default manager did not publish the feature: %v", got)
	}
	h.bus.mu.Lock()
	h.bus.current[capable].presence.Capabilities = nil
	h.bus.mu.Unlock()
	if got := h.hello().Features; slices.Contains(got, assistantwire.CapabilityChannelProxyPreserve) {
		t.Fatalf("an ordinary manager feature survived removal of its capability: %v", got)
	}
	h.bus.mu.Lock()
	h.bus.current[capable].presence.Capabilities = []string{assistantwire.CapabilityChannelProxyPreserve}
	delete(h.bus.current, capable)
	h.bus.mu.Unlock()
	if got := h.hello().Features; slices.Contains(got, assistantwire.CapabilityChannelProxyPreserve) {
		t.Fatalf("a disconnected default manager retained the feature: %v", got)
	}
}
