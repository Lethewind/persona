package resident

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

// The first manager that says what it takes is the one that counts. A question that says nothing does not use that up,
// and a later one does not change it.
func TestApplyManagerFeaturesTakesTheFirstThatSays(t *testing.T) {
	var once sync.Once
	var tools, tunnel, leases, patches, goals, firstTry atomic.Bool
	says := func(features ...string) bool {
		ApplyManagerFeatures(features, &once, &tools, &tunnel, &leases, &patches, &goals, &firstTry)
		return patches.Load()
	}
	if says() {
		t.Fatal("a manager that says nothing takes changes to a list")
	}
	if !says(nodeproto.SourcePermissions, nodeproto.SessionListPatch) {
		t.Fatal("the question that said nothing used up the first announcement")
	}
	if !says(nodeproto.ToolVisibility) || tools.Load() {
		t.Fatal("a later question changed what was announced")
	}
}
