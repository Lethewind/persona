package integration_test

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt/integration"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	_ "github.com/nwverse/persona/server/internal/modules/all"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type desktopDiscoveryHub struct {
	assistant.Hub
	webpublishadapt.HubClient
	cfg assistantwire.ArtifactBusConfig
}

func (desktopDiscoveryHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Locale: "en"}, nil
}

func (desktopDiscoveryHub) Tell(string, any) error { return nil }

func (desktopDiscoveryHub) DeviceCall(context.Context, assistant.DeviceCall) (json.RawMessage, error) {
	return json.RawMessage(`{"devices":[]}`), nil
}

func (h desktopDiscoveryHub) ArtifactsConfig(context.Context) (assistantwire.ArtifactBusConfig, error) {
	return h.cfg, nil
}

type desktopDiscoveryDevices struct {
	assistant.Devices
	machine  string
	sessions []proto.Session
}

func (d *desktopDiscoveryDevices) Has(id string) bool         { return id == d.machine }
func (d *desktopDiscoveryDevices) Canonical(id string) string { return id }
func (d *desktopDiscoveryDevices) List() []devices.Summary {
	return []devices.Summary{{ID: d.machine, Name: "Desk Mac", Online: true}}
}
func (d *desktopDiscoveryDevices) ConnectedNodeIDs() []string { return []string{d.machine} }
func (d *desktopDiscoveryDevices) Summary(id string) (devices.Summary, bool) {
	return devices.Summary{ID: id, Name: "Desk Mac", Online: true}, id == d.machine
}
func (d *desktopDiscoveryDevices) Shown(id string) (devices.Shown, bool) {
	return devices.Shown{Listed: id == d.machine}, id == d.machine
}
func (d *desktopDiscoveryDevices) Sessions(id string) ([]proto.Session, bool) {
	if id != d.machine {
		return nil, false
	}
	out := make([]proto.Session, len(d.sessions))
	copy(out, d.sessions)
	return out, true
}
func (d *desktopDiscoveryDevices) HeldMessages(string, i18n.Lang) map[string][]proto.UndeliveredMessage {
	return nil
}
func (d *desktopDiscoveryDevices) Session(id, sid string) (proto.Session, bool) {
	if id != d.machine {
		return proto.Session{}, false
	}
	for _, s := range d.sessions {
		if s.SessionID == sid {
			return s, true
		}
	}
	return proto.Session{}, false
}

func TestMain(main *testing.M) { integration.RunChild(); os.Exit(main.Run()) }

func TestDesktopToolSetDiscoveryAndNoFolding(t *testing.T) {
	ctx := t.Context()
	const (
		machine = "desk-mac"
		liveSID = "desktop-agy-11111111-2222-3333-4444-555555555555"
	)
	devs := &desktopDiscoveryDevices{
		machine: machine,
		sessions: []proto.Session{
			{MachineID: machine, SessionID: liveSID, Title: "Desktop chat", Status: proto.StatusWorking},
		},
	}
	s := assistant.New(assistant.Options{
		Hub:     desktopDiscoveryHub{cfg: assistantwire.ArtifactBusConfig{Enabled: true, PublicOrigin: "https://pages.example.com"}},
		Devices: devs,
	})

	manager := integration.Manager(t)
	s.SetExtensions(manager)
	discover := func(svc *assistant.Service, session string) assistantwire.MCPToolsReply {
		t.Helper()
		raw, _ := json.Marshal(assistantwire.MCPToolsQuery{
			SessionID:      wireids.SessionID(session),
			Assistant:      false,
			Guest:          false,
			ToolSet:        assistantwire.ToolSetDesktop,
			WithVisibility: true,
		})
		res, handled, err := svc.NodeRequest(ctx, machine, assistantwire.NodeMCPTools, raw)
		if err != nil || !handled {
			t.Fatalf("NodeRequest(%q): handled=%v err=%v", session, handled, err)
		}
		b, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		var out assistantwire.MCPToolsReply
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// Shared Desktop discovery (empty session) and live Desktop session expose only web_publish, unfolded and eager.
	for _, sid := range []string{"", liveSID} {
		out := discover(s, sid)
		if out.Folding {
			t.Fatalf("desktop discovery (%q) set folding=true", sid)
		}
		if len(out.Tools) != 1 || out.Tools[0].Name != assistantwire.ArtifactToolName || out.Tools[0].DeferLoading {
			t.Fatalf("desktop discovery (%q) tools = %+v, want only eager %s", sid, out.Tools, assistantwire.ArtifactToolName)
		}
	}

	// Unknown session fails closed.
	if out := discover(s, "desktop-agy-99999999-9999-9999-9999-999999999999"); len(out.Tools) != 0 {
		t.Fatalf("unknown desktop session listed tools = %+v, want empty", out.Tools)
	}

	// Disabled web publishing returns no tools.
	sDisabled := assistant.New(assistant.Options{
		Hub:     desktopDiscoveryHub{cfg: assistantwire.ArtifactBusConfig{Enabled: false}},
		Devices: devs,
	})
	sDisabled.SetExtensions(manager)
	if out := discover(sDisabled, ""); len(out.Tools) != 0 {
		t.Fatalf("disabled web publishing listed tools = %+v, want empty", out.Tools)
	}
}
