//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/closeout"
)

// New wraps the devices in logicalDevices whenever the store keeps logical conversations, which the hub's database
// does. The wrapper promotes only the Devices interface's methods, so the optional capabilities the assistant looks
// for must be asked of the physical devices, or the deployed assistant never finds them (#12928).

func TestMachineRedeployThroughLogicalDevices(t *testing.T) {
	s, d := newMachineRedeployService(t, Device{ID: "box-1", Name: "Studio Mac", Online: true, Reachable: true})
	s.devs = logicalTestDevices(d, s)
	out, err := callMachineRedeploy(t, s, "box-1")
	if err != nil {
		t.Fatalf("redeploy through the logical devices: %v", err)
	}
	if !strings.Contains(strings.ToLower(out), "success") {
		t.Fatalf("the result does not read back a successful redeploy: %q", out)
	}
	if got := d.startedIDs(); len(got) != 1 || got[0] != "box-1" {
		t.Fatalf("started deployments on %v, want only box-1", got)
	}
}

func TestNodeCapabilitiesThroughLogicalDevices(t *testing.T) {
	s, _ := newTaskService(t)
	s.devs = logicalTestDevices(closeoutDevices(newFleetDevs()), s)
	if got := s.closeoutForm("box", "en"); got != closeout.MarkdownExample("en") {
		t.Fatalf("a node announcing markdown closeouts got the XML form through the logical devices: %q", got)
	}
}

// The models component (internal/assistant/models, #23574) reaches the devices through its Host's DeviceLayer, which
// is the same wrapper: a type assertion on it misses the same capabilities. So does one on the Host's Nodes in the
// BotMux Owner Union ID (internal/assistant/botmuxowner), on the Host's Devs in the auth relay (authrelay), on the
// devs of the node adapters (nodeadapters), in the agents switch (agentswitch), in the supervision instructions
// (task/supervisionpolicy; their Hosts' NodeReady and NodeAnnounced ask the physical devices) or in the Agents display
// settings (agentprefs), all once root code.
func TestOptionalDeviceCapabilitiesAreAskedOfThePhysicalDevices(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"models", "botmuxowner", "authrelay", "nodeadapters", "agentswitch", "task/supervisionpolicy", "agentprefs"} {
		component, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, component...)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			a, ok := n.(*ast.TypeAssertExpr)
			if !ok {
				return true
			}
			if call, ok := a.X.(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "DeviceLayer" {
					t.Errorf("%s: a type assertion on the Host's DeviceLayer misses what logicalDevices does not promote: assert on the Host's PhysicalDeviceLayer()", fset.Position(a.Pos()))
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Nodes" || sel.Sel.Name == "Devs") {
					t.Errorf("%s: a type assertion on the Host's %s misses what logicalDevices does not promote: "+
						"give the Host a method that asks the physical devices", fset.Position(a.Pos()), sel.Sel.Name)
				}
				return true
			}
			sel, ok := a.X.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "devs" {
				return true
			}
			if star, ok := a.Type.(*ast.StarExpr); ok {
				id, alias := star.X.(*ast.Ident) // the wrapper by the root's alias, or by its logicalhistory name (#35687)
				if moved, ok := star.X.(*ast.SelectorExpr); alias && id.Name == "logicalDevices" || ok && moved.Sel.Name == "LogicalDevices" {
					return true
				}
			}
			t.Errorf("%s: a type assertion on devs misses what logicalDevices does not promote: assert on s.physicalDevices()", fset.Position(a.Pos()))
			return true
		})
	}
}
