package hub

import (
	"context"
	"testing"
)

// TestSharingIsRegisteredManagerStoreDistinction pins the fallback semantics
// moved into publicshare: without a bus-identity store an online manager is
// registered via presence, while a present store is authoritative even when
// its roster is empty.
func TestSharingIsRegisteredManagerStoreDistinction(t *testing.T) {
	const managerID = "mgr-reg-fallback"
	ctx := context.Background()

	cases := []struct {
		name      string
		withStore bool
		want      bool
	}{
		{name: "no bus store falls back to online presence", want: true},
		{name: "empty bus roster is authoritative", withStore: true, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(t)
			// The manager has a live connection in both cases.
			h.bus.current = map[string]*busConn{managerID: {}}
			if tc.withStore {
				// An empty roster (zero-value memIdents returns no identities).
				h.bus.idents = &memIdents{}
			}
			if got := h.isRegisteredManager(ctx, managerID); got != tc.want {
				t.Fatalf("isRegisteredManager() = %v, want %v", got, tc.want)
			}
		})
	}
}
