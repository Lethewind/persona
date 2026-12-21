package updateprogram

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// visitStubInventory supplies the empty live-client set VisitUpgradeClients merges around.
type visitStubInventory struct{}

func (visitStubInventory) Snapshot(context.Context, time.Time) (map[string]assistantwire.ClientApp, bool) {
	return nil, false
}

func (visitStubInventory) DeviceNames(context.Context, time.Time) (map[string]string, error) {
	return nil, nil
}

func (visitStubInventory) IsRevoked(string) bool { return false }

func (visitStubInventory) LiveClients() []LiveClient { return nil }

func visitDeps(request Requester) PreflightDeps {
	return PreflightDeps{
		Inventory: visitStubInventory{},
		Requesters: func(context.Context) []Requester {
			return []Requester{request}
		},
	}
}

func TestVisitUpgradeClientsIncludesRequesterRequesting(t *testing.T) {
	t.Parallel()
	request := NewRequester("phone", assistantwire.ClientApp{Platform: "android", Version: "1.2", Build: "12"})
	calls := 0
	var id string
	var active, requesting bool
	var build string
	VisitUpgradeClients(context.Background(), visitDeps(request), map[string]assistantwire.ClientApp{},
		func(gotID string, app assistantwire.ClientApp, gotActive, gotRequesting bool) {
			calls++
			id, active, requesting, build = gotID, gotActive, gotRequesting, app.Build
		})
	if calls != 1 || id != "phone" || !active || !requesting || build != "12" {
		t.Fatalf("requester not emitted as an active requesting client: calls=%d id=%q active=%v requesting=%v build=%q",
			calls, id, active, requesting, build)
	}
}

// TestUpgradeRequestBeforeHello keeps the request-projection matrix the root Hub test covered before the visit
// logic converged here. A request preceding its hello projects its own protocols, except when it is the exact
// build already recorded for that client.
func TestUpgradeRequestBeforeHello(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		version, build           string
		protocol, minHub         int
		wantProtocol, wantMinHub int
	}{
		{"1", "8", 2, 1, 2, 1},
		{"1", "7", 2, 0, 2, 0},
		{"1", "7", 0, 1, 0, 1},
		{"1", "8", 0, 0, 0, 0},
		{"2", "7", 0, 0, 0, 0},
		{"1", "7", 0, 0, 1, 1},
	} {
		request := NewRequester("phone", assistantwire.ClientApp{
			Platform:       "android",
			Version:        test.version,
			Build:          test.build,
			ClientProtocol: test.protocol,
			MinHubProtocol: test.minHub,
		})
		apps := map[string]assistantwire.ClientApp{"phone": {
			Platform: "android", Version: "1", Build: "7", ClientProtocol: 1, MinHubProtocol: 1,
		}}
		var got assistantwire.ClientApp
		VisitUpgradeClients(context.Background(), visitDeps(request), apps,
			func(_ string, app assistantwire.ClientApp, _, _ bool) { got = app })
		if got.Version != test.version || got.Build != test.build ||
			got.ClientProtocol != test.wantProtocol || got.MinHubProtocol != test.wantMinHub {
			t.Fatalf("request %+v became %+v", request, got)
		}
	}
}
