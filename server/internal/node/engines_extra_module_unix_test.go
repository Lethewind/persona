//go:build (linux || darwin) && (!node_shard || node_launcher)

package node

import (
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

func TestTakeoverScreenHostTern(t *testing.T) {
	useWatchDrivers(t, "module."+testExtraModule)
	n, _ := testNode(t)
	opened := n.takeoverScreenHost(host.Tern)
	if opened == nil || opened.Kind() != host.Tern || n.takeoverScreenHost(host.Rex) != nil {
		t.Fatalf("unexpected takeover fallback: %v", opened)
	}
	setHubModules([]string{moduleswitch.Marker})
	if n.takeoverScreenHost(host.Tern) != nil {
		t.Fatal("takeover opened a disabled driver")
	}
	n.hosts = host.NewRegistry(opened)
	if n.takeoverScreenHost(host.Tern) != opened {
		t.Fatal("takeover ignored the running host")
	}
}
