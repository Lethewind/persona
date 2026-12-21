package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// Orca's pins reach the API, stay while the computer is unreachable (from its snapshot) and while Orca's catalog fails
// (kept rows, after the pins listed now), and clear at the next successful read.
func TestOrcaWorkspacePinsSurviveSnapshotsAndFailures(t *testing.T) {
	store := newMemoryBoardStore()
	d := newBoardDevs()
	var mu sync.Mutex
	orcaFails := false
	orca := []proto.Workspace{
		{ID: "second", Source: "orca", SourceID: "second", Cwd: "/w/second", PinOrder: 1, Available: true},
		{ID: "first", Source: "orca", SourceID: "first", Cwd: "/w/first", PinOrder: 3, Available: true},
		{ID: "plain", Source: "orca", SourceID: "plain", Cwd: "/w/plain", Available: true},
	}
	paseo := proto.Workspace{ID: "paseo", Source: "paseo", SourceID: "paseo", Cwd: "/w/paseo", PinnedAt: "2026-11-16T10:00:00Z",
		PinOrder: 2, Available: true}
	d.add("laptop", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != "workspaces.list" {
			return nil, errors.New("unexpected request: " + method)
		}
		mu.Lock()
		defer mu.Unlock()
		if orcaFails {
			only := paseo
			only.PinOrder = 1
			return proto.WorkspacesResponse{Workspaces: []proto.Workspace{only},
				Errors: []proto.WorkspaceSourceError{{Source: "orca", Error: "catalog unavailable"}}}, nil
		}
		return proto.WorkspacesResponse{Workspaces: append(append([]proto.Workspace(nil), orca...), paseo)}, nil
	})
	s := newBoardService(store, d)
	read := func(service *assistant.Service) map[string]int {
		t.Helper()
		w := catalogRequest(service, "/api/v1/workspaces?fresh=1")
		var result proto.WorkspacesResponse
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result.Workspaces) != 4 {
			t.Fatalf("workspace catalog: %d %s", w.Code, w.Body)
		}
		got := map[string]int{}
		for _, row := range result.Workspaces {
			if row.MachineID != "laptop" {
				t.Fatalf("row of another computer: %+v", row)
			}
			got[row.SourceID] = row.PinOrder
		}
		return got
	}
	listed := map[string]int{"second": 1, "paseo": 2, "first": 3, "plain": 0}
	if got := read(s); !maps.Equal(got, listed) {
		t.Fatalf("listed: %v, want %v", got, listed)
	}
	d.setOnline("laptop", false)
	restarted := newBoardService(store, d)
	if got := read(restarted); !maps.Equal(got, listed) {
		t.Fatalf("unreachable computer, from its snapshot: %v, want %v", got, listed)
	}
	d.setOnline("laptop", true)
	mu.Lock()
	orcaFails = true
	mu.Unlock()
	if got, want := read(restarted), map[string]int{"paseo": 1, "second": 2, "first": 3, "plain": 0}; !maps.Equal(got, want) {
		t.Fatalf("Orca's catalog failing: %v, want %v", got, want)
	}
	mu.Lock()
	orcaFails = false
	for i := range orca {
		orca[i].PinOrder = 0
	}
	paseo.PinOrder = 1
	mu.Unlock()
	if got, want := read(restarted), map[string]int{"paseo": 1, "second": 0, "first": 0, "plain": 0}; !maps.Equal(got, want) {
		t.Fatalf("unpinned in Orca: %v, want %v", got, want)
	}
}

func TestPaseoWorkspacePinsSurviveSnapshotsAndClearOnRefresh(t *testing.T) {
	store := newMemoryBoardStore()
	d := newBoardDevs()
	pin := "2026-11-16T13:00:00Z"
	d.add("laptop", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != "workspaces.list" {
			return nil, errors.New("unexpected workspace mutation")
		}
		return proto.WorkspacesResponse{Workspaces: []proto.Workspace{
			{ID: "pinned", Source: "paseo", SourceID: "pinned", ProjectID: "project", Cwd: "/w/app", PinnedAt: pin, Available: true},
			{ID: "sibling", Source: "paseo", SourceID: "sibling", ProjectID: "project", Cwd: "/w/app", Available: true},
		}}, nil
	})
	s := newBoardService(store, d)
	read := func(service *assistant.Service) []proto.Workspace {
		t.Helper()
		w := catalogRequest(service, "/api/v1/workspaces?fresh=1")
		var result proto.WorkspacesResponse
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result.Workspaces) != 2 {
			t.Fatalf("workspace catalog: %d %s", w.Code, w.Body)
		}
		return result.Workspaces
	}
	assertPin := func(rows []proto.Workspace, expected string) {
		t.Helper()
		for _, w := range rows {
			want := ""
			if w.SourceID == "pinned" {
				want = expected
			}
			if w.PinnedAt != want || w.MachineID != "laptop" || w.Source != "paseo" {
				t.Fatalf("native pin lost or assigned to its sibling: %+v", w)
			}
		}
	}
	assertPin(read(s), pin)
	d.setOnline("laptop", false)
	restarted := newBoardService(store, d)
	assertPin(read(restarted), pin)
	pin = ""
	d.setOnline("laptop", true)
	assertPin(read(restarted), "")
	d.setOnline("laptop", false)
	assertPin(read(restarted), "")
}
