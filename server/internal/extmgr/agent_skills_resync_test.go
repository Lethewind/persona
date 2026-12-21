package extmgr

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"
)

type manifestInvalidatingDevices struct {
	mu  sync.Mutex
	ids []string
}

func (d *manifestInvalidatingDevices) Has(string) bool { return false }
func (d *manifestInvalidatingDevices) CallNode(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
	return nil, errOffline
}
func (d *manifestInvalidatingDevices) InvalidateCapabilityManifest(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ids = append(d.ids, id)
}

func TestResyncAgentSkillsClearsDigestsAndInvalidatesManifests(t *testing.T) {
	devs := &manifestInvalidatingDevices{}
	m := New(Options{Dir: t.TempDir(), Config: &Config{}, Devices: devs})
	m.extensions = &extensions{}
	m.extensions.agentSkillsState.remember("box-a", "digest-old")
	m.machines = []*Machine{
		{cfg: MachineConfig{ID: "box-a"}},
		{cfg: MachineConfig{ID: "box-b"}},
	}

	m.ResyncAgentSkills(t.Context())

	if got := m.extensions.agentSkillsState.took("box-a"); got != "" {
		t.Fatalf("ResyncAgentSkills did not clear remembered digest: got %q", got)
	}
	devs.mu.Lock()
	got := slices.Clone(devs.ids)
	devs.mu.Unlock()
	slices.Sort(got)
	if !slices.Equal(got, []string{"box-a", "box-b"}) {
		t.Fatalf("invalidated manifests = %v, want [box-a box-b]", got)
	}
}
