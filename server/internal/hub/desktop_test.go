package hub

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A Linux computer's desktop (#18142) is the manager's to report: the hub projects it onto the machine row as it
// came, opens the live screen's port only when the report says so, and tells the apps again when it changes.
func TestLinuxDesktopFromTheManagersReport(t *testing.T) {
	h := newTestHub(t)
	m := newMachine(h, MachineConfig{ID: "m1", Name: "m1"})
	m.mu.Lock()
	m.info = proto.NodeInfo{OS: "linux"}
	m.mu.Unlock()

	if s := m.snapshot(); s.Desktop != nil || h.screenAllowed(m) || h.portAllowed(m, screenPort) {
		t.Fatalf("no report: no desktop, no screen: %+v", s.Desktop)
	}

	answering := map[string]extwire.MachineExtras{
		"m1": {Desktop: &proto.Desktop{VNC: true, Version: "RFB 003.008", SecurityTypes: []int{19, 2}}, ScreenPort: true},
	}
	h.ext.report.Store(&extwire.Report{Machines: answering})
	s := m.snapshot()
	if s.Desktop == nil || !s.Desktop.VNC || s.Desktop.Version != "RFB 003.008" || len(s.Desktop.SecurityTypes) != 2 {
		t.Fatalf("the machine row carries the handshake: %+v", s.Desktop)
	}
	if s.Computer != nil || s.Browser != nil {
		t.Fatal("nothing Mac-specific comes with it")
	}
	if !h.screenAllowed(m) || !h.portAllowed(m, screenPort) || h.portAllowed(m, 5901) {
		t.Fatal("no port reported: 5900, and only it, is open through the same relay gate as a Mac's")
	}

	// A VNC server on another port (configured on the node, or display :1): that port is the screen's, 5900 is not.
	h.ext.report.Store(&extwire.Report{Machines: map[string]extwire.MachineExtras{
		"m1": {Desktop: &proto.Desktop{VNC: true, Port: 5901, Version: "RFB 003.008"}, ScreenPort: true},
	}})
	if s := m.snapshot(); s.Desktop == nil || s.Desktop.Port != 5901 {
		t.Fatalf("the port goes to the apps: %+v", s.Desktop)
	}
	if !h.portAllowed(m, 5901) || h.portAllowed(m, screenPort) {
		t.Fatal("only the reported VNC port is open")
	}

	gone := map[string]extwire.MachineExtras{"m1": {Desktop: &proto.Desktop{}}}
	if machineExtrasEqual(answering, gone) {
		t.Fatal("a desktop that stopped answering is a change the apps hear about (its ScreenPort)")
	}
	h.ext.report.Store(&extwire.Report{Machines: gone})
	if s := m.snapshot(); s.Desktop == nil || s.Desktop.VNC || h.screenAllowed(m) {
		t.Fatalf("no server (or offline): no VNC, the port shut: %+v", s.Desktop)
	}
}

func TestMachineExtrasEqualDesktop(t *testing.T) {
	ts := time.Date(2026, 12, 1, 6, 0, 0, 0, time.UTC)

	port5900 := map[string]extwire.MachineExtras{
		"m1": {Desktop: &proto.Desktop{VNC: true, Port: 5900, Version: "RFB 003.008", SecurityTypes: []int{2}, Checked: ts}, ScreenPort: true},
	}
	port5900Same := map[string]extwire.MachineExtras{
		"m1": {Desktop: &proto.Desktop{VNC: true, Port: 5900, Version: "RFB 003.008", SecurityTypes: []int{2}, Checked: ts.In(time.FixedZone("CST", 8*3600))}, ScreenPort: true},
	}
	port5901 := map[string]extwire.MachineExtras{
		"m1": {Desktop: &proto.Desktop{VNC: true, Port: 5901, Version: "RFB 003.008", SecurityTypes: []int{2}, ScreenVideo: &proto.ScreenVideo{Version: 1, Codecs: []string{"h264"}, Permission: "granted"}, Checked: ts}, ScreenPort: true},
	}
	handshakeChanged := map[string]extwire.MachineExtras{
		"m1": {Desktop: &proto.Desktop{VNC: true, Port: 5900, Version: "RFB 003.008", SecurityTypes: []int{19, 2}, Checked: ts}, ScreenPort: true},
	}
	nilDesktop := map[string]extwire.MachineExtras{"m1": {Desktop: nil}}
	nilDesktopSame := map[string]extwire.MachineExtras{"m1": {}}
	emptyTypesNil := map[string]extwire.MachineExtras{"m1": {Desktop: &proto.Desktop{VNC: false, SecurityTypes: nil}}}
	emptyTypesSlice := map[string]extwire.MachineExtras{"m1": {Desktop: &proto.Desktop{VNC: false, SecurityTypes: []int{}}}}

	if !machineExtrasEqual(port5900, port5900Same) {
		t.Fatal("identical Desktop payloads (including same Checked instant across zones) must compare equal")
	}
	if !machineExtrasEqual(nilDesktop, nilDesktopSame) {
		t.Fatal("nil Desktop payloads must compare equal")
	}
	if !machineExtrasEqual(emptyTypesNil, emptyTypesSlice) {
		t.Fatal("nil and empty SecurityTypes slices must compare equal")
	}
	if machineExtrasEqual(nilDesktop, emptyTypesNil) {
		t.Fatal("nil Desktop (module off/non-Linux) vs non-nil Desktop (Linux without VNC) must compare unequal")
	}
	if machineExtrasEqual(port5900, port5901) {
		t.Fatal("a Linux VNC port change while VNC stays up must compare unequal so apps receive the new port")
	}
	if machineExtrasEqual(port5900, handshakeChanged) {
		t.Fatal("a Linux VNC handshake change while VNC stays up must compare unequal so apps receive the updated handshake")
	}
	if machineExtrasEqual(nilDesktop, port5900) {
		t.Fatal("Desktop appearing must compare unequal")
	}

	// Wire JSON shape stays identical to the previous raw-JSON field: omitted when nil, nested object when present.
	bNil, err := json.Marshal(extwire.MachineExtras{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(bNil), `"desktop"`) {
		t.Fatalf("nil Desktop must be omitted on the wire: %s", bNil)
	}
	bSet, err := json.Marshal(port5901["m1"])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(bSet), `"desktop":{"vnc":true,"port":5901,"version":"RFB 003.008","security_types":[2]`) {
		t.Fatalf("unexpected wire JSON for Desktop: %s", bSet)
	}
	var roundTrip extwire.MachineExtras
	if err := json.Unmarshal(bSet, &roundTrip); err != nil {
		t.Fatal(err)
	}
	if !desktopEqual(port5901["m1"].Desktop, roundTrip.Desktop) {
		t.Fatalf("round-trip Desktop mismatch: got %+v, want %+v", roundTrip.Desktop, port5901["m1"].Desktop)
	}
}
