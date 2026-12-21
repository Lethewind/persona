//go:build !node_shard || node_session

package node

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestOfflineRefreshTTL(t *testing.T) {
	cases := []struct {
		name string
		scan time.Duration
		want time.Duration
	}{
		{name: "cold or cheap scan keeps the floor", scan: 0, want: offlineCacheTTL},
		{name: "fast scan", scan: 5 * time.Second, want: offlineCacheTTL},
		{name: "scan at the floor", scan: offlineCacheTTL, want: offlineCacheTTL},
		{name: "slow scan paces the interval to its cost", scan: 45 * time.Second, want: 45 * time.Second},
		{name: "very slow scan is capped", scan: 10 * time.Minute, want: offlineCacheMaxTTL},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := offlineRefreshTTL(tc.scan); got != tc.want {
				t.Fatalf("offlineRefreshTTL(%s) = %s, want %s", tc.scan, got, tc.want)
			}
		})
	}
}

// TestAppendOfflineAdaptiveWindow proves a slow previous scan stretches the freshness window past the old fixed 20s:
// a cache stamped 30s ago with a 60s scan cost is still served instead of triggering a full rescan. The cached
// sentinel would be dropped by a rescan of the node's empty project dir.
func TestAppendOfflineAdaptiveWindow(t *testing.T) {
	n, _, _ := herdrNode(t)
	key := n.offlineCacheKey()

	offlineCache.Lock()
	oldAt, oldDur, oldHome, oldList := offlineCache.at, offlineCache.scanDur, offlineCache.home, offlineCache.list
	offlineCache.Unlock()
	t.Cleanup(func() {
		offlineCache.Lock()
		offlineCache.at, offlineCache.scanDur, offlineCache.home, offlineCache.list = oldAt, oldDur, oldHome, oldList
		offlineCache.Unlock()
	})

	sentinel := proto.Session{SessionID: "adaptive-cache-sentinel"}
	offlineCache.Lock()
	offlineCache.at = time.Now().Add(-30 * time.Second) // older than the fixed 20s floor
	offlineCache.scanDur = 60 * time.Second             // adaptive TTL is 60s
	offlineCache.home = key
	offlineCache.list = []proto.Session{sentinel}
	offlineCache.Unlock()

	got := n.appendOffline(nil, map[string]bool{})
	if len(got) != 1 || got[0].SessionID != sentinel.SessionID {
		t.Fatalf("within the adaptive window appendOffline = %+v, want the cached sentinel (no rescan)", got)
	}

	// Beyond the cap the cache is stale again and a rescan drops the sentinel.
	offlineCache.Lock()
	offlineCache.at = time.Now().Add(-(offlineCacheMaxTTL + time.Second))
	offlineCache.Unlock()
	got = n.appendOffline(nil, map[string]bool{})
	for _, s := range got {
		if s.SessionID == sentinel.SessionID {
			t.Fatalf("after the cap window the stale sentinel was still served: %+v", got)
		}
	}
}
