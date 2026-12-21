package machinecards

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestErrorCode(t *testing.T) {
	no := false
	yes := true
	seen := time.Now()
	for _, c := range []struct {
		name string
		m    proto.Machine
		kind string
		want string
	}{
		{"online", proto.Machine{Online: true}, KindLink, ""},
		{"online, another build it can update", proto.Machine{Online: true, NodeMismatch: true, CanDeploy: &yes}, KindLink, ""},
		{"online, too old to update from here", proto.Machine{Online: true, NodeMismatch: true, CanDeploy: &no}, KindLink, ErrorCodeNodeOutdated},
		{"online, the hub has no build for it", proto.Machine{Online: true, NodeMismatch: true, CanDeploy: &no, DeployNoPackage: true}, KindLink, ""}, // #10566
		{"online, incompatible, no build for it", proto.Machine{Online: true, NodeMismatch: true, CanDeploy: &no, DeployNoPackage: true,
			NodeIncompatible: "node_protocol_old"}, KindLink, ErrorCodeNodeOutdated},
		{"the hub's own machine", proto.Machine{Online: true, NodeMismatch: true, CanDeploy: &no}, "local", ""},
		{"node service down", proto.Machine{Error: "Persona Link: 本机的常驻 node 没在运行（/home/u/.persona/node-attach.sock 连不上）：persona-link node install",
			LastSeen: seen}, KindLink, ErrorCodeNodeServiceDown},
		{"node service down, the link's own words", proto.Machine{Error: "Persona Link: 本机的" + link.NodeDownMarker + "（127.0.0.1:1 连不上）",
			LastSeen: seen}, KindService, ErrorCodeNodeServiceDown},
		{"never connected", proto.Machine{Error: "等这台电脑的 Persona Link 连上来"}, KindLink, ErrorCodeNeverConnected},
		{"link went away", proto.Machine{Error: "link closed: failed to get reader", LastSeen: seen}, KindLink, ErrorCodeLinkOffline},
		{"service machine offline", proto.Machine{Error: "dial tcp: refused", LastSeen: seen}, KindService, ErrorCodeLinkOffline},
		{"ssh machine offline", proto.Machine{Error: "ssh: refused", LastSeen: seen}, "ssh", ""},
	} {
		if got := ErrorCode(c.m, c.kind); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestNodeMismatch(t *testing.T) {
	for _, c := range []struct {
		hub, node string
		want      bool
	}{
		{"a1b2c3d-202610290900", "a1b2c3d-202610290900", false},
		{"a1b2c3d-202610290900", "9f8e7d6-202610281200", true},
		{"dev", "9f8e7d6-202610281200", false},
		{"a1b2c3d-202610290900", "", false}, // offline / unknown
	} {
		if got := NodeMismatch(c.hub, c.node); got != c.want {
			t.Errorf("%q vs %q: %v", c.hub, c.node, got)
		}
	}
}
