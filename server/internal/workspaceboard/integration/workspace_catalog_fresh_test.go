package integration_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestWorkspaceCatalogFreshReflectsAcknowledgedChanges(t *testing.T) {
	store := newMemoryBoardStore()
	raw, _ := json.Marshal([]proto.Workspace{{Source: "herdr", SourceID: "old", Title: "Before", Cwd: "/work/weather", Available: true}})
	if err := store.SaveWorkspaceSnapshot(context.Background(), "fast", raw); err != nil {
		t.Fatal(err)
	}
	var current []proto.Workspace
	d := newBoardDevs()
	d.add("fast", func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		if method == "workspaces.list" {
			return proto.WorkspacesResponse{Workspaces: current}, nil
		}
		return directoryNode(ctx, method, raw)
	})
	s := newBoardService(store, d)
	for _, title := range []string{"Created", "Renamed", ""} {
		current = nil
		if title != "" {
			current = []proto.Workspace{{Source: "herdr", SourceID: "new", Title: title, Cwd: "/work/weather", Available: true}}
		}
		w := catalogRequest(s, "/api/v1/workspaces?fresh=1")
		var got struct {
			Workspaces []proto.Workspace `json:"workspaces"`
			Stale      *bool             `json:"stale"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if w.Code != 200 || got.Stale == nil || *got.Stale {
			t.Fatalf("fresh response: %d %s", w.Code, w.Body)
		}
		if title == "" {
			if len(got.Workspaces) != 0 {
				t.Fatalf("removed workspace remained: %s", w.Body)
			}
		} else if len(got.Workspaces) != 1 || got.Workspaces[0].Title != title {
			t.Fatalf("acknowledged %s not visible: %s", title, w.Body)
		}
	}
}

func TestWorkspaceCatalogFreshDoesNotReusePreMutationFlight(t *testing.T) {
	store := newMemoryBoardStore()
	raw, _ := json.Marshal([]proto.Workspace{{Source: "herdr", SourceID: "old", Title: "Before", Cwd: "/work/weather", Available: true}})
	if err := store.SaveWorkspaceSnapshot(context.Background(), "fast", raw); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	var calls atomic.Int32
	d := newBoardDevs()
	d.add("fast", func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		if method != "workspaces.list" {
			return directoryNode(ctx, method, raw)
		}
		title := "After"
		if calls.Add(1) == 1 {
			close(entered)
			<-release
			title = "Before"
		}
		return proto.WorkspacesResponse{Workspaces: []proto.Workspace{{Source: "herdr", SourceID: "new", Title: title, Cwd: "/work/weather", Available: true}}}, nil
	})
	s := newBoardService(store, d)
	ordinary := catalogRequest(s, "/api/v1/workspaces")
	if !strings.Contains(ordinary.Body.String(), "Before") || strings.Contains(ordinary.Body.String(), `"stale"`) {
		t.Fatalf("legacy response changed: %s", ordinary.Body)
	}
	<-entered
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- catalogRequest(s, "/api/v1/workspaces?fresh=1") }()
	select {
	case w := <-done:
		t.Fatalf("fresh read returned before host discovery: %s", w.Body)
	case <-time.After(100 * time.Millisecond):
	}
	unblock()
	select {
	case w := <-done:
		if w.Code != 200 || !strings.Contains(w.Body.String(), "After") || strings.Contains(w.Body.String(), "Before") || calls.Load() != 2 {
			t.Fatalf("reused pre-mutation read: %d %s calls=%d", w.Code, w.Body, calls.Load())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fresh read did not finish")
	}
}

func TestWorkspaceCatalogFreshTimeoutReturnsStaleSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the fresh read's 1.5 s bound passes on the bubble's clock
		store := newMemoryBoardStore()
		raw, _ := json.Marshal([]proto.Workspace{{Source: "herdr", SourceID: "old", Cwd: "/work/weather", Available: true}})
		if err := store.SaveWorkspaceSnapshot(context.Background(), "slow", raw); err != nil {
			t.Fatal(err)
		}
		release := make(chan struct{})
		defer close(release)
		d := newBoardDevs()
		d.add("slow", func(context.Context, string, json.RawMessage) (any, error) {
			<-release
			return proto.WorkspacesResponse{}, nil
		})
		s := newBoardService(store, d)
		start := time.Now()
		w := catalogRequest(s, "/api/v1/workspaces?fresh=1")
		elapsed := time.Since(start)
		t.Logf("bounded fresh fallback: %s", elapsed)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "/work/weather") || !strings.Contains(w.Body.String(), `"stale":true`) || elapsed < 1200*time.Millisecond || elapsed >= 1800*time.Millisecond {
			t.Fatalf("unbounded or unmarked fallback: %s HTTP%d %s", elapsed, w.Code, w.Body)
		}
	})
}

func TestWorkspaceCatalogDoesNotOfferUnverifiedSessionDirectory(t *testing.T) {
	d := newBoardDevs()
	s := newBoardService(newMemoryBoardStore(), d)
	d.add("laptop", func(ctx context.Context, method string, p json.RawMessage) (any, error) {
		if method == "fs.stat" {
			return nil, context.DeadlineExceeded
		}
		return proto.WorkspacesResponse{}, nil
	})
	d.setSessions("laptop", []proto.Session{{SessionID: "old", Cwd: "/old"}})
	for _, path := range []string{"/api/v1/workspaces?fresh=1", "/api/v1/workspaces"} {
		w := catalogRequest(s, path)
		var res proto.WorkspacesResponse
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &res) != nil || len(res.Workspaces) != 1 || res.Workspaces[0].Available || res.Workspaces[0].LastSeen != "" {
			t.Fatalf("unverified session-only folder on %s: %s", path, w.Body)
		}
	}
}
