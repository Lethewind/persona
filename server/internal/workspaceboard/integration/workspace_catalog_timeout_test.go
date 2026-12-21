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

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type catalogRefreshStore struct {
	*memoryBoardStore
	saved chan struct{}
}

func (s *catalogRefreshStore) SaveWorkspaceSnapshot(ctx context.Context, machine string, raw json.RawMessage) error {
	err := s.memoryBoardStore.SaveWorkspaceSnapshot(ctx, machine, raw)
	if err == nil {
		s.saved <- struct{}{}
	}
	return err
}

func TestWorkspaceCatalogCachedRequestsDoNotWaitForDiscovery(t *testing.T) {
	store := newMemoryBoardStore()
	raw, _ := json.Marshal([]proto.Workspace{{Source: "herdr", SourceID: "old", Cwd: "/work/old", Available: true}})
	if err := store.SaveWorkspaceSnapshot(context.Background(), "slow", raw); err != nil {
		t.Fatal(err)
	}
	d := newBoardDevs()
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	d.add("slow", func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
		if method != "workspaces.list" {
			return directoryNode(ctx, method, nil)
		}
		if calls.Add(1) == 1 {
			close(entered)
		}
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return proto.WorkspacesResponse{Workspaces: []proto.Workspace{{Source: "herdr", SourceID: "new", Cwd: "/work/new", Available: true}}}, nil
	})
	observed := &catalogRefreshStore{memoryBoardStore: store, saved: make(chan struct{}, 1)}
	s := newBoardService(observed, d)
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	clientCtx, cancelClient := context.WithCancel(context.Background())
	defer cancelClient()
	call := func() <-chan *httptest.ResponseRecorder {
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			r := httptest.NewRequest("GET", "/api/v1/workspaces", nil).WithContext(clientCtx)
			r.Header.Set(assistantwire.RoleHeader, "full")
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			done <- w
		}()
		return done
	}
	started := time.Now()
	first := call()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("no background discovery")
	}
	for _, done := range []<-chan *httptest.ResponseRecorder{first, call(), call()} {
		select {
		case w := <-done:
			if w.Code != 200 || !strings.Contains(w.Body.String(), "/work/old") {
				t.Fatalf("cached response: %d %s", w.Code, w.Body)
			}
		case <-time.After(250 * time.Millisecond):
			t.Fatal("cached request waited for node IO")
		}
	}
	t.Logf("three cached responses while node blocked: %s", time.Since(started))
	if calls.Load() != 1 {
		t.Fatalf("overlapping refreshes: %d", calls.Load())
	}
	cancelClient()
	unblock()
	select {
	case <-observed.saved:
	case <-time.After(2 * time.Second):
		t.Fatal("refresh did not finish")
	}
	rows, err := store.ListWorkspaceSnapshots(context.Background())
	if err != nil || len(rows) != 1 || !strings.Contains(string(rows[0].Data), "/work/new") {
		t.Fatalf("background snapshot: %v %v", rows, err)
	}
}

func TestWorkspaceCatalogColdSlowNodeDoesNotExhaustThreeSecondBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the stalled node's one-second budget passes on the bubble's clock
		d := newBoardDevs()
		d.add("slow", func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})
		d.add("fast", directoryNode)
		s := newBoardService(newMemoryBoardStore(), d)
		r := httptest.NewRequest("GET", "/api/v1/workspaces", nil)
		ctx, cancel := context.WithTimeout(r.Context(), 2500*time.Millisecond)
		defer cancel()
		r = r.WithContext(ctx)
		r.Header.Set(assistantwire.RoleHeader, "full")
		w := httptest.NewRecorder()
		started := time.Now()
		s.ServeHTTP(w, r)
		elapsed := time.Since(started)
		t.Logf("cold catalog with healthy and stalled nodes: %s", elapsed)
		if elapsed >= 1800*time.Millisecond {
			t.Fatalf("stalled node exceeded its one-second discovery budget: %s", elapsed)
		}
		if ctx.Err() != nil || w.Code != 200 || !strings.Contains(w.Body.String(), "/work/weather") || !strings.Contains(w.Body.String(), "slow") || !strings.Contains(w.Body.String(), "deadline") {
			t.Fatalf("slow node exhausted caller budget or lost healthy catalog/error: ctx=%v HTTP %d %s", ctx.Err(), w.Code, w.Body)
		}
	})
}
