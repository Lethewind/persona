package hub

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestLoadConfigMachineTrust(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PERSONA_HOME", "")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if _, err := LoadConfig(); err != nil {
		t.Fatal(err)
	}
	for _, trust := range []string{"", "personal", "work"} {
		t.Run("trust_"+trust, func(t *testing.T) {
			body, _ := json.Marshal(map[string]any{
				"token":    "example-token",
				"machines": []MachineConfig{{ID: "computer", Name: "Computer", Kind: "ssh", SSHHost: "box.example", Trust: trust}},
			})
			if err := os.WriteFile(filepath.Join(home, ".persona", "hub.json"), body, 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadConfig()
			if err != nil {
				t.Fatalf("trust %q: unexpected error %v", trust, err)
			}
			if len(cfg.Machines) != 1 || cfg.Machines[0].ID != "computer" || cfg.Machines[0].Name != "Computer" || cfg.Machines[0].SSHHost != "box.example" {
				t.Fatalf("machine dropped or altered: %+v", cfg.Machines)
			}
			if cfg.Machines[0].Trust != "" {
				t.Fatalf("legacy trust %q was not normalized to personal: %+v", trust, cfg.Machines[0])
			}
		})
	}
}

func TestAssistantPlacementTreatsWorkAsPersonal(t *testing.T) {
	for _, trust := range []string{"", "personal", "work"} {
		t.Run("trust_"+trust, func(t *testing.T) {
			h := newTestHub(t)
			for _, cfg := range []MachineConfig{{ID: "local", Kind: "local", Trust: trust}, {ID: "personal", Kind: "ssh"}} {
				m := &Machine{cfg: cfg, hub: h}
				h.machines = append(h.machines, m)
				h.byID[cfg.ID] = m
				h.cfg.Machines = append(h.cfg.Machines, cfg)
			}
			hello, err := (assistantLink{h}).Hello(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if hello.Assistant.MachineID != "local" || len(hello.Assistant.WorkMachines) != 0 {
				t.Fatalf("placement: %+v", hello.Assistant)
			}
			// A manager that owns only the legacy work computer still places the assistant on it.
			h.devices.assign = map[string]string{"personal": "other"}
			placed := h.placedFor(hello, assistantwire.AssistantID)
			if placed.Assistant.MachineID != "local" || len(placed.Assistant.WorkMachines) != 0 {
				t.Fatalf("placement for own manager: %+v", placed.Assistant)
			}
		})
	}
}

func TestAbsorbedWorkAliasDoesNotBlockAssistantPlacement(t *testing.T) {
	h := newTestHub(t)
	cfg := MachineConfig{ID: "personal", Kind: "local"}
	m := &Machine{cfg: cfg, hub: h}
	h.machines, h.byID[cfg.ID] = []*Machine{m}, m
	h.cfg.Machines = []MachineConfig{cfg, {ID: "work-alias", Trust: "work"}}
	h.devices.absorbed = map[string]string{"work-alias": cfg.ID}
	if got := h.defaultAssistantMachine(); got != "personal" {
		t.Fatalf("assistant default %q, want personal", got)
	}
}

func TestLegacyWorkConfigHandoverKeepsMachine(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PERSONA_HOME", "")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if _, err := LoadConfig(); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{
		"token":    "example-token",
		"machines": []MachineConfig{{ID: "legacy-work", Name: "Desktop", Kind: "ssh", Trust: "work", SSHHost: "box.example.com"}},
	})
	if err := os.WriteFile(filepath.Join(home, ".persona", "hub.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	h := newTestHub(t)
	h.cfg.Machines = loaded.Machines
	cfg := h.devicesConfig()
	if len(cfg.Machines) != 1 {
		t.Fatalf("handover: %+v", cfg.Machines)
	}
	var machine MachineConfig
	if err := json.Unmarshal(cfg.Machines[0], &machine); err != nil || machine.ID != "legacy-work" || machine.Trust != "" {
		t.Fatalf("manager handover: %+v, %v", machine, err)
	}
	entries := h.recordEntries()
	if len(entries) != 1 || entries[0].ID != "legacy-work" || entries[0].Cfg.(MachineConfig).Trust != "" || entries[0].Cfg.(MachineConfig).SSHHost != "" {
		t.Fatalf("mesh handover: %+v", entries)
	}
}

func TestMemberHubWorkPathDoesNotBlockAssistantPlacement(t *testing.T) {
	h := newTestHub(t)
	m := &Machine{cfg: MachineConfig{ID: "remote", Kind: "hub"}, hub: h, derived: true,
		paths: []pathInfo{{Via: viaHub, HubID: "member", ID: "computer"}}}
	h.machines, h.byID[m.cfg.ID] = []*Machine{m}, m
	for _, trust := range []string{"", "work", "personal"} {
		h.mesh.view.Store(&meshView{hubs: map[string]*viewHub{"member": {rec: &hubRecord{Machines: []recMachine{{ID: "computer", Cfg: MachineConfig{Trust: trust}}}}}}})
		if got := h.defaultAssistantMachine(); got != "remote" {
			t.Fatalf("trust %q: assistant %q, want remote", trust, got)
		}
	}
}
