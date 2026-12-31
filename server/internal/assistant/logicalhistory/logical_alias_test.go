package logicalhistory

import (
	"context"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/deeplink"
	"testing"
)

type aliasDevices struct {
	ports.Devices
	followed []string
}

func (*aliasDevices) Canonical(machine string) string {
	if machine == "former" {
		return "current"
	}
	return machine
}

func (d *aliasDevices) Follow(_ context.Context, machine, session string, _ bool) error {
	d.followed = append(d.followed, machine+"/"+session)
	return nil
}

type aliasHost struct {
	fakeHost
	conv *db.LogicalConversation
}

func (h aliasHost) LogicalConversation(context.Context, ports.LogicalConversationStore, string, string) (*db.LogicalConversation, error) {
	return h.conv, nil
}

type deviceServices struct {
	DeviceServices
	devices ports.Devices
}

func (p deviceServices) DeviceLayer() ports.Devices { return p.devices }

func TestAliasFollowsAndLinksTheSameRoot(t *testing.T) {
	for _, registered := range []string{"former", "current"} {
		base := platformtest.NewBase(t)
		conv := &db.LogicalConversation{MachineID: registered, SessionID: "root", Epoch: 1, Segments: []logwire.Segment{
			{Ordinal: 1, ID: "one", State: "active", MachineID: "current", SessionID: "active"}}}
		base.SetStore(&readStore{MemStore: base.MemStore(), inputStore: inputStore{conv: conv}})
		raw := &aliasDevices{}
		s := New(aliasHost{fakeHost{base}, conv}, WithDeviceServices(deviceServices{devices: raw}))
		d := NewLogicalDevices(raw, s)
		for _, machine := range []string{"former", "current"} {
			raw.followed = nil
			if err := d.Follow(t.Context(), machine, "root", true); err != nil || len(raw.followed) != 1 || raw.followed[0] != "current/active" {
				t.Fatalf("registered as %s, followed through %s: %v %v", registered, machine, raw.followed, err)
			}
			if got, want := s.ConversationLink("root", machine, "manager"), deeplink.ConversationOf("root", "current", "manager"); got != want {
				t.Fatalf("link through %s: %s, want %s", machine, got, want)
			}
		}
		raw.followed = nil
		if err := d.Follow(t.Context(), "elsewhere", "root", true); err == nil || len(raw.followed) != 0 {
			t.Fatalf("another computer followed the root: %v %v", raw.followed, err)
		}
		if err := d.Follow(t.Context(), "current", "active", true); err == nil {
			t.Fatal("a private segment was followed")
		}
	}
}
