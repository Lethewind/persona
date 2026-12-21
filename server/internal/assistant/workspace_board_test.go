//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/workspaceboard"
)

func TestWorkspaceBoardMetadataNeverExecutesSession(t *testing.T) {
	store := newMemoryBoardStore()
	d := newBoardDevs()
	s, f := newBoardService(t, store, d)
	var mu sync.Mutex
	methods := []string{}
	d.add("laptop", func(ctx context.Context, method string, p json.RawMessage) (any, error) {
		mu.Lock()
		methods = append(methods, method)
		mu.Unlock()
		return directoryNode(ctx, method, p)
	})
	st := boardState(t, boardCall(s, "POST", "/api/v1/workspace-board", `{"revision":0,"action":"add_card","machine_id":"laptop","cwd":"/alias","title":"Fix weather","column_id":"todo"}`, roleFull))
	if len(st.Cards) != 1 || st.Cards[0].Cwd != "/work/weather" {
		t.Fatalf("noncanonical card: %+v", st)
	}
	f.mu.Lock()
	events := append([]string(nil), f.events...)
	f.mu.Unlock()
	if len(events) != 1 || events[0] != "workspace_board" {
		t.Fatalf("the apps were not told of the change as before: %v", events)
	}
	id := st.Cards[0].ID
	mu.Lock()
	methods = nil
	mu.Unlock()
	d.setOnline("laptop", false)
	st = boardState(t, boardCall(s, "POST", "/api/v1/workspace-board", `{"revision":1,"action":"move_card","id":"`+id+`","column_id":"done"}`, roleFull))
	if st.Cards[0].ColumnID != "done" || st.Cards[0].Archived {
		t.Fatal("Done must not archive the workspace")
	}
	boardState(t, boardCall(s, "POST", "/api/v1/workspace-board", `{"revision":2,"action":"update_card","id":"`+id+`","archived":true}`, roleFull))
	st = boardState(t, boardCall(s, "POST", "/api/v1/workspace-board", `{"revision":3,"action":"update_card","id":"`+id+`","archived":false,"pinned":true}`, roleFull))
	if st.Cards[0].Archived || !st.Cards[0].Pinned {
		t.Fatal("restore/pin missing")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(methods) != 0 {
		t.Fatalf("metadata move invoked a node: %v", methods)
	}
	// A new manager on the same store preserves the card even without any online machine.
	restarted, _ := newBoardService(t, store, newBoardDevs())
	got := boardState(t, boardCall(restarted, "GET", "/api/v1/workspace-board", "", roleFull))
	if got.Revision != 4 || len(got.Cards) != 1 {
		t.Fatalf("restart lost board: %+v", got)
	}
}

func TestWorkspaceBoardValidationAndRoles(t *testing.T) {
	d := newBoardDevs()
	s, _ := newBoardService(t, newMemoryBoardStore(), d)
	d.add("laptop", directoryNode)
	for _, body := range []string{`{"action":"add_column","title":"Other"}`, `{"revision":0,"action":"add_card","machine_id":"unknown","cwd":"/work/weather","column_id":"todo"}`, `{"revision":0,"action":"add_card","machine_id":"laptop","cwd":"/missing","column_id":"todo"}`, `{"revision":0,"action":"add_card","machine_id":"laptop","cwd":"/work/weather","column_id":"todo","source":"forged"}`} {
		w := boardCall(s, "POST", "/api/v1/workspace-board", body, roleFull)
		if w.Code != 400 {
			t.Fatalf("HTTP %d for %s: %s", w.Code, body, w.Body)
		}
	}
	for _, path := range []string{"/api/v1/workspace-board", "/api/v1/workspaces"} {
		w := boardCall(s, "GET", path, "", roleAnswer)
		if w.Code != 200 {
			t.Fatalf("read-only GET %s: %d %s", path, w.Code, w.Body)
		}
		if path == "/api/v1/workspace-board" && !strings.Contains(w.Body.String(), `"can_write":false`) {
			t.Fatal(w.Body.String())
		}
	}
	if w := boardCall(s, "POST", "/api/v1/workspace-board", `{"revision":0,"action":"add_column","title":"Other"}`, roleAnswer); w.Code != 403 {
		t.Fatal(w.Code)
	}
	boardState(t, boardCall(s, "POST", "/api/v1/workspace-board", `{"revision":0,"action":"add_column","title":"Other"}`, roleFull))
	if w := boardCall(s, "POST", "/api/v1/workspace-board", `{"revision":0,"action":"add_column","title":"Stale"}`, roleFull); w.Code != 409 {
		t.Fatal(w.Code)
	}
	unsupported, _ := newBoardService(t, nil, nil)
	if w := boardCall(unsupported, "GET", "/api/v1/workspace-board", "", roleFull); w.Code != 503 {
		t.Fatal(w.Code)
	}
}

func TestWorkspacesIncludeEmptyAndPersistOffline(t *testing.T) {
	store := newMemoryBoardStore()
	d := newBoardDevs()
	s, _ := newBoardService(t, store, d)
	d.add("laptop", directoryNode)
	d.add("server", directoryNode)
	w := discoverBoardCatalog(s)
	if w.Code != 200 {
		t.Fatal(w.Body)
	}
	var result struct {
		Workspaces []proto.Workspace `json:"workspaces"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &result)
	if len(result.Workspaces) != 2 || result.Workspaces[0].ID == result.Workspaces[1].ID {
		t.Fatalf("empty or cross-machine spaces lost: %s", w.Body)
	}
	chosen := result.Workspaces[0]
	if chosen.MachineID != "laptop" {
		t.Fatal(chosen)
	}
	raw, _ := json.Marshal(map[string]any{"revision": 0, "action": "add_card", "machine_id": "laptop", "workspace_id": chosen.ID, "column_id": "todo"})
	st := boardState(t, boardCall(s, "POST", "/api/v1/workspace-board", string(raw), roleFull))
	if st.Cards[0].Source != "herdr" {
		t.Fatal(st)
	}
	d.setOnline("laptop", false)
	w = discoverBoardCatalog(s)
	_ = json.Unmarshal(w.Body.Bytes(), &result)
	for _, ws := range result.Workspaces {
		if ws.MachineID == "laptop" && (ws.Online || ws.Available || ws.LastSeen == "") {
			t.Fatalf("offline snapshot misrepresented: %+v", ws)
		}
	}
	rd := newBoardDevs()
	rd.add("laptop", nil)
	restarted, _ := newBoardService(t, store, rd)
	w = discoverBoardCatalog(restarted)
	if !strings.Contains(w.Body.String(), chosen.ID) {
		t.Fatalf("restart lost last workspace: %s", w.Body)
	}
}

func TestWorkspaceBoardConcurrentMutations(t *testing.T) {
	s, _ := newBoardService(t, newMemoryBoardStore(), nil)
	var wg sync.WaitGroup
	results := make(chan int, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- boardCall(s, "POST", "/api/v1/workspace-board", `{"revision":0,"action":"add_column","title":"Review"}`, roleFull).Code
		}()
	}
	wg.Wait()
	close(results)
	counts := map[int]int{}
	for c := range results {
		counts[c]++
	}
	if counts[200] != 1 || counts[409] != 1 {
		t.Fatal(counts)
	}
}

func TestWorkspaceBoardSessionOnlySurvivesUnavailableHost(t *testing.T) {
	store := newMemoryBoardStore()
	d := newBoardDevs()
	s, _ := newBoardService(t, store, d)
	d.add("laptop", func(ctx context.Context, method string, p json.RawMessage) (any, error) {
		if method == "workspaces.list" {
			return nil, errors.New("host not running")
		}
		return directoryNode(ctx, method, p)
	})
	d.setSessions("laptop", []proto.Session{{SessionID: "external", Cwd: "/work/weather", SpaceName: "Weather"}})
	w := discoverBoardCatalog(s)
	var list proto.WorkspacesResponse
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	if len(list.Workspaces) != 1 || !list.Workspaces[0].Available {
		t.Fatalf("session-only directory lost: %s", w.Body)
	}
	raw, _ := json.Marshal(map[string]any{"revision": 0, "action": "add_card", "machine_id": "laptop", "workspace_id": list.Workspaces[0].ID, "column_id": "todo"})
	boardState(t, boardCall(s, "POST", "/api/v1/workspace-board", string(raw), roleFull))
	// Discovery, including an unbound external session directory, was already committed before restart.
	rd := newBoardDevs()
	rd.add("laptop", nil)
	restarted, _ := newBoardService(t, store, rd)
	w = discoverBoardCatalog(restarted)
	var restored proto.WorkspacesResponse
	_ = json.Unmarshal(w.Body.Bytes(), &restored)
	if len(restored.Workspaces) != 1 || restored.Workspaces[0].LastSeen == "" || restored.Workspaces[0].Online {
		t.Fatalf("restart lost session snapshot: %s", w.Body)
	}
}

func TestWorkspaceBoardCanonicalMachineAndMissingDirectory(t *testing.T) {
	d := newBoardDevs()
	s, _ := newBoardService(t, newMemoryBoardStore(), d)
	var missing bool
	d.add("canonical", func(ctx context.Context, method string, p json.RawMessage) (any, error) {
		if method == "fs.stat" && missing {
			return map[string]any{"stats": []map[string]string{{"path": "/work/weather", "kind": "missing"}}}, nil
		}
		return directoryNode(ctx, method, p)
	})
	d.absorbed["alias"] = "canonical" // the same computer: "alias" reaches it
	st := boardState(t, boardCall(s, "POST", "/api/v1/workspace-board", `{"revision":0,"action":"add_card","machine_id":"alias","cwd":"/work/weather","column_id":"todo"}`, roleFull))
	if st.Cards[0].MachineID != "canonical" {
		t.Fatal("alias not normalized")
	}
	if w := boardCall(s, "POST", "/api/v1/workspace-board", `{"revision":1,"action":"add_card","machine_id":"canonical","cwd":"/work/weather","column_id":"todo"}`, roleFull); w.Code != 400 {
		t.Fatalf("duplicate alias binding accepted: %s", w.Body)
	}
	missing = true
	w := discoverBoardCatalog(s)
	var list proto.WorkspacesResponse
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	if len(list.Workspaces) != 1 || list.Workspaces[0].Available {
		t.Fatalf("deleted directory reported available: %s", w.Body)
	}
}

func TestWorkspaceBoardLateMachineAlias(t *testing.T) {
	store := newMemoryBoardStore()
	d := newBoardDevs()
	s, _ := newBoardService(t, store, d)
	d.add("alias", directoryNode)
	bound := boardState(t, boardCall(s, "POST", "/api/v1/workspace-board", `{"revision":0,"action":"add_card","machine_id":"alias","cwd":"/work/weather","column_id":"review"}`, roleFull))
	id := bound.Cards[0].ID
	extra := qualifyWorkspace("alias", proto.Workspace{Source: "herdr", SourceID: "empty", Cwd: "/work/empty", Title: "Empty"})
	raw, _ := json.Marshal([]proto.Workspace{extra})
	_ = store.SaveWorkspaceSnapshot(context.Background(), "alias", raw)
	d.add("canonical", directoryNode)
	d.mu.Lock()
	delete(d.machines, "alias")
	d.order = []string{"canonical"}
	d.absorbed["alias"] = "canonical"
	d.mu.Unlock()
	projected := boardState(t, boardCall(s, "GET", "/api/v1/workspace-board", "", roleFull))
	card := projected.Cards[0]
	if card.ID != id || card.ColumnID != "review" || card.MachineID != "canonical" || card.WorkspaceID == bound.Cards[0].WorkspaceID {
		t.Fatalf("late alias lost identity/routing: %+v", card)
	}
	stored, _ := store.WorkspaceBoard(context.Background())
	if stored.Cards[0].MachineID != "alias" {
		t.Fatal("presentation changed durable binding")
	}
	if w := boardCall(s, "POST", "/api/v1/workspace-board", `{"revision":1,"action":"add_card","machine_id":"canonical","cwd":"/work/weather","column_id":"todo"}`, roleFull); w.Code != 400 {
		t.Fatalf("late alias allowed duplicate: %s", w.Body)
	}
	updated := boardState(t, boardCall(s, "POST", "/api/v1/workspace-board", `{"revision":1,"action":"update_card","id":"`+id+`","archived":true}`, roleFull))
	if updated.Cards[0].MachineID != "canonical" || !updated.Cards[0].Archived {
		t.Fatal("mutation response lost projected identity")
	}
	if w := boardCall(s, "POST", "/api/v1/workspace-board", `{"revision":2,"action":"add_card","machine_id":"canonical","cwd":"/work/weather","column_id":"todo"}`, roleFull); w.Code != 400 {
		t.Fatal("archived alias allowed duplicate")
	}
	d.setOnline("canonical", false)
	var list proto.WorkspacesResponse
	w := discoverBoardCatalog(s)
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	if len(list.Workspaces) != 2 {
		t.Fatalf("absorbed alias snapshot lost: %s", w.Body)
	}
	for _, item := range list.Workspaces {
		if item.MachineID != "canonical" || item.Online || item.Available {
			t.Fatalf("cached alias routing incorrect: %+v", item)
		}
	}
	// A newer complete catalog wins, rather than reviving deleted alias spaces.
	_ = store.SaveWorkspaceSnapshot(context.Background(), "canonical", json.RawMessage(`[]`))
	w = discoverBoardCatalog(s)
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	if len(list.Workspaces) != 1 || list.Workspaces[0].Cwd != "/work/weather" {
		t.Fatalf("stale alias catalog revived: %s", w.Body)
	}
}

func TestWorkspacesFailedSourcesKeepQualifiedAliasSnapshot(t *testing.T) {
	store := newMemoryBoardStore()
	main, unread := true, false
	cached := []proto.Workspace{
		{ID: "retained", Source: "orca", SourceID: "retained", Title: "Retained", Cwd: "/work/retained/.",
			ParentSourceID: "root", ProjectID: "project", ProjectName: "Project", ProjectPath: "/work/project",
			IsMain: &main, Unread: &unread, SidebarStatus: "working", WorkspaceKind: "worktree", Head: "example", Index: 3,
			Branch: "topic", Online: true, Available: true, LastSeen: "2026-01-01T00:00:00Z"},
		{ID: "current", Source: "orca", SourceID: "current", Title: "Old title", Cwd: "/work/current"},
		{ID: "legacy", MachineID: "alias", Title: "Legacy", Cwd: "/work/legacy/.", LastSeen: "2026-01-01T00:00:00Z"},
		{ID: "removed", Source: "herdr", SourceID: "removed", Title: "Removed", Cwd: "/work/removed"},
	}
	cached[0] = qualifyWorkspace("alias", cached[0])
	cached[1] = qualifyWorkspace("alias", cached[1])
	raw, err := json.Marshal(cached)
	if err != nil {
		t.Fatal(err)
	}
	// The latest alias catalog wins even when an older canonical snapshot was listed first.
	store.snapshots["canonical"] = db.WorkspaceSnapshotRow{MachineID: "canonical", Data: json.RawMessage(`[]`), UpdatedAt: time.Unix(1, 0)}
	store.snapshots["alias"] = db.WorkspaceSnapshotRow{MachineID: "alias", Data: raw, UpdatedAt: time.Unix(2, 0)}
	d := newBoardDevs()
	d.absorbed["alias"] = "canonical"
	current := proto.Workspace{ID: "current", Source: "orca", SourceID: "current", Title: "Current", Cwd: "/work/current", Available: true}
	d.add("canonical", func(context.Context, string, json.RawMessage) (any, error) {
		return proto.WorkspacesResponse{Workspaces: []proto.Workspace{current}, Errors: []proto.WorkspaceSourceError{
			{Source: "orca", Error: "catalog unavailable"}, {Source: "workspace", Error: "catalog unavailable"},
		}}, nil
	})
	s, _ := newBoardService(t, store, d)
	read := func(t *testing.T, service *Service, expectedErrors int) map[string]proto.Workspace {
		t.Helper()
		w := discoverBoardCatalog(service)
		var response struct {
			Workspaces []proto.Workspace         `json:"workspaces"`
			Errors     []workspaceDiscoveryError `json:"errors"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != 200 {
			t.Fatalf("workspace catalog: HTTP %d, error %v, body %s", w.Code, err, w.Body)
		}
		if len(response.Workspaces) != 3 || len(response.Errors) != expectedErrors {
			t.Fatalf("workspace catalog lost cached rows or errors: %s", w.Body)
		}
		for _, failure := range response.Errors {
			if failure.MachineID != "canonical" {
				t.Fatalf("failure retained an alias: %+v", failure)
			}
		}
		out := map[string]proto.Workspace{}
		for _, item := range response.Workspaces {
			out[item.ID] = item
		}
		return out
	}
	got := read(t, s, 2)
	want := map[string]proto.Workspace{}
	for _, item := range []proto.Workspace{current, cached[0], cached[2]} {
		item = qualifyWorkspace("canonical", item)
		item.Online = true
		if item.SourceID == "current" {
			item.LastSeen = got[item.ID].LastSeen
			if _, err := time.Parse(time.RFC3339Nano, item.LastSeen); err != nil {
				t.Fatal("current workspace lost its discovery time")
			}
		} else {
			item.Available = false
		}
		want[item.ID] = item
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("qualified failed-source catalog: got %+v, want %+v", got, want)
	}
	// Qualification must precede duplicate checks, not just final response encoding: the stored catalog has no
	// second copy of the current row, preserves Orca metadata and drops the successful source's deleted space.
	var persisted []proto.Workspace
	if err := json.Unmarshal(store.snapshots["canonical"].Data, &persisted); err != nil || len(persisted) != len(want) {
		t.Fatalf("persisted catalog has duplicate or missing rows: %+v, error %v", persisted, err)
	}
	for _, item := range persisted {
		if !reflect.DeepEqual(item, want[item.ID]) {
			t.Fatalf("persisted workspace differs: %+v", item)
		}
	}
	if string(store.snapshots["alias"].Data) != string(raw) {
		t.Fatal("projecting an alias changed its durable snapshot")
	}
	saved := string(store.snapshots["canonical"].Data)
	for _, c := range []struct {
		name   string
		online bool
		errors int
	}{{"offline restart", false, 0}, {"failed catalog restart", true, 1}} {
		t.Run(c.name, func(t *testing.T) {
			rd := newBoardDevs()
			rd.absorbed["alias"] = "canonical"
			if c.online {
				rd.add("canonical", func(context.Context, string, json.RawMessage) (any, error) {
					return nil, errors.New("catalog unavailable")
				})
			} else {
				rd.add("canonical", nil)
			}
			restarted, _ := newBoardService(t, store, rd)
			got := read(t, restarted, c.errors)
			for id, item := range want {
				item.Online, item.Available = c.online, false
				if !reflect.DeepEqual(got[id], item) {
					t.Fatalf("restart changed cached metadata or identity: got %+v, want %+v", got[id], item)
				}
			}
			if string(store.snapshots["canonical"].Data) != saved {
				t.Fatal("an unavailable node rewrote its last successful snapshot")
			}
		})
	}
}

func TestWorkspacesUseVerifiedSessionDirectory(t *testing.T) {
	d := newBoardDevs()
	s, _ := newBoardService(t, newMemoryBoardStore(), d)
	d.add("laptop", directoryNode)
	sessions := []proto.Session{{SessionID: "external", Cwd: "/work/alias", WorkspaceCwd: "/work/weather"}}
	d.setSessions("laptop", sessions)
	w := discoverBoardCatalog(s)
	var list proto.WorkspacesResponse
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	if len(list.Workspaces) != 1 || list.Workspaces[0].Cwd != "/work/weather" {
		t.Fatalf("symlink produced duplicate directories: %s", w.Body)
	}
	dirs, _ := s.boardSessions("laptop")
	candidate := dirs[0].workspace("laptop")
	if candidate.Cwd != "/work/weather" || candidate.SourceID != "/work/weather" {
		t.Fatalf("session fallback ignored verified path: %+v", candidate)
	}
}

// PUT /api/v1/workspace-board/settings: an over-the-cap body is 413 too_large, not "needs enabled".
func TestWorkspaceBoardSettingsBodyLimit(t *testing.T) {
	s, _ := newBoardService(t, newSettingsBoardStore(), nil)
	body := `{"enabled":true,"note":"` + strings.Repeat("x", 16<<10) + `"}`
	w := boardCall(s, "PUT", "/api/v1/workspace-board/settings", body, roleFull)
	if w.Code != 413 || !strings.Contains(w.Body.String(), proto.CodeTooLarge) {
		t.Fatalf("oversized settings body: %d %s", w.Code, w.Body)
	}
}

func TestWorkspacesHiddenByDirectoryFlagPreservesBoardCardsAndAvoidsStaleSnapshots(t *testing.T) {
	store := newMemoryBoardStore()
	d := newBoardDevs()
	dev := d.add("laptop", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case "workspaces.list":
			return proto.WorkspacesResponse{Workspaces: []proto.Workspace{
				{ID: "hidden-hide", Source: "codex_app", SourceID: "p-hide", Title: "Hidden", Cwd: "/work/secret/app", Available: true},
				{ID: "hidden-home", Source: "claude_desktop", SourceID: "p-home", Title: "HomeSecret", Cwd: "/data/home/u/.private/proj", Available: true},
				{ID: "hidden-block", Source: "herdr", SourceID: "w-block", Title: "Blocked", Cwd: "/work/blocked/job", Available: true},
				{ID: "visible", Source: "herdr", SourceID: "w-visible", Title: "Visible", Cwd: "/work/visible", Available: true},
				{ID: "disabled", Source: "herdr", SourceID: "w-disabled", Title: "Disabled", Cwd: "/work/disabled", Available: true},
				{ID: "spoofed", Source: "herdr", SourceID: "w-spoofed", Title: "Spoofed", Cwd: "/work/open", Available: true, HiddenByDirectory: true},
			}}, nil
		case "workspace.resolve":
			return proto.Workspace{ID: "/work/secret/app", Source: "directory", SourceID: "/work/secret/app", Title: "Hidden", Cwd: "/work/secret/app", Available: true}, nil
		case "fs.stat":
			return map[string]any{"stats": []map[string]string{{"path": "/work/secret/app", "kind": "dir"}}}, nil
		default:
			return nil, errors.New("unexpected method: " + method)
		}
	})
	dev.home, dev.homeReal = "/home/u", "/data/home/u"
	s, _ := newBoardService(t, store, d)
	dirs := &memAgentDirs{rules: map[string][]proto.HiddenAgentDir{}}
	s.agentDirs = dirs
	dirs.set(t, "laptop",
		proto.HiddenAgentDir{Pattern: "/work/secret", Enabled: true, Action: proto.AgentDirHide},
		proto.HiddenAgentDir{Pattern: "~/.private", Enabled: true, Action: proto.AgentDirHide},
		proto.HiddenAgentDir{Pattern: "/work/blocked/*", Enabled: true, Action: proto.AgentDirBlock},
		proto.HiddenAgentDir{Pattern: "/work/disabled", Enabled: false, Action: proto.AgentDirHide},
	)
	// Explicit Workspace Board card bound to a hidden folder still binds and reports availability.
	st := boardState(t, boardCall(s, "POST", "/api/v1/workspace-board", `{"revision":0,"action":"add_card","machine_id":"laptop","cwd":"/work/secret/app","column_id":"todo"}`, roleFull))
	if len(st.Cards) != 1 || st.Cards[0].Cwd != "/work/secret/app" {
		t.Fatalf("board card binding broke: %+v", st)
	}
	readFlags := func() map[string]proto.Workspace {
		t.Helper()
		w := discoverBoardCatalog(s)
		if w.Code != 200 {
			t.Fatalf("HTTP %d: %s", w.Code, w.Body)
		}
		var resp proto.WorkspacesResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		bySourceID := map[string]proto.Workspace{}
		for _, item := range resp.Workspaces {
			bySourceID[item.SourceID] = item
		}
		return bySourceID
	}
	got := readFlags()
	if !got["p-hide"].HiddenByDirectory || !got["p-hide"].Available {
		t.Fatalf("hide rule should tag workspace without dropping board availability: %+v", got["p-hide"])
	}
	if !got["p-home"].HiddenByDirectory {
		t.Fatalf("~ rule through symlinked homeReal should tag workspace: %+v", got["p-home"])
	}
	if !got["w-block"].HiddenByDirectory {
		t.Fatalf("block rule should also tag workspace: %+v", got["w-block"])
	}
	for _, id := range []string{"w-visible", "w-disabled", "w-spoofed"} {
		if got[id].HiddenByDirectory {
			t.Fatalf("%s must not be marked hidden: %+v", id, got[id])
		}
	}
	// Stored snapshots must not bake in hidden_by_directory.
	if strings.Contains(string(store.snapshots["laptop"].Data), `"hidden_by_directory":true`) {
		t.Fatalf("snapshot persisted hidden_by_directory: %s", store.snapshots["laptop"].Data)
	}
	// Turning the rule off clears the flag immediately, even while the machine is offline.
	d.setOnline("laptop", false)
	dirs.set(t, "laptop", proto.HiddenAgentDir{Pattern: "/work/secret", Enabled: false, Action: proto.AgentDirHide})
	got = readFlags()
	if got["p-hide"].HiddenByDirectory || got["p-home"].HiddenByDirectory || got["w-block"].HiddenByDirectory {
		t.Fatalf("disabling/removing rules left stale hidden flags while offline: %+v", got)
	}
}

func TestWorkspaceSuggestionsExcludeMissingAndTestDirectories(t *testing.T) {
	const valid = "/tmp/my-project"
	const deleted = "/work/old-project"
	const staleHost = "/work/deleted-terminal (deleted)"
	const scratch = "/tmp/persona-example-suite.sample/TestStart/002"
	store := newMemoryBoardStore()
	d := newBoardDevs()
	s, _ := newBoardService(t, store, d)
	d.add("laptop", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case "workspaces.list":
			return proto.WorkspacesResponse{Workspaces: []proto.Workspace{
				{ID: "stale", Source: "herdr", Cwd: staleHost, Available: true},
			}}, nil
		case "fs.stat":
			var req struct{ Paths []string }
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			stats := make([]map[string]string, 0, len(req.Paths))
			for _, path := range req.Paths {
				kind := "missing"
				if path == valid || path == scratch {
					kind = "dir"
				}
				stats = append(stats, map[string]string{"path": path, "kind": kind})
			}
			return map[string]any{"stats": stats}, nil
		default:
			return nil, errors.New("unexpected method: " + method)
		}
	})
	d.setSessions("laptop", []proto.Session{
		{SessionID: "good", Cwd: valid},
		{SessionID: "old", Cwd: deleted},
		{SessionID: "test", Cwd: scratch, SpaceName: "Codex conversation"},
	})
	read := func() map[string]proto.Workspace {
		t.Helper()
		w := discoverBoardCatalog(s)
		var resp proto.WorkspacesResponse
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &resp) != nil {
			t.Fatalf("workspaces HTTP %d: %s", w.Code, w.Body)
		}
		rows := map[string]proto.Workspace{}
		for _, row := range resp.Workspaces {
			rows[row.Cwd] = row
		}
		return rows
	}

	rows := read()
	t.Run("deleted", func(t *testing.T) {
		for _, dir := range []string{deleted, staleHost} {
			if rows[dir].Available {
				t.Errorf("deleted directory is selectable: %q", dir)
			}
		}
		if !rows[valid].Available {
			t.Error("ordinary directory is missing from suggestions")
		}
	})
	t.Run("scratch", func(t *testing.T) {
		if _, ok := rows[scratch]; ok {
			t.Error("test directory entered the workspace catalog")
		}
		if strings.Contains(string(store.snapshots["laptop"].Data), scratch) {
			t.Error("test directory entered the workspace snapshot")
		}
	})
	t.Run("legacy snapshot", func(t *testing.T) {
		raw, err := json.Marshal([]proto.Workspace{
			sessionDirectory{cwd: valid}.workspace("laptop"),
			sessionDirectory{cwd: scratch}.workspace("laptop"),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveWorkspaceSnapshot(t.Context(), "laptop", raw); err != nil {
			t.Fatal(err)
		}
		d.setOnline("laptop", false)
		rows := read()
		if _, ok := rows[scratch]; ok {
			t.Error("test directory leaked from an old snapshot")
		}
		if row, ok := rows[valid]; !ok || row.Available {
			t.Errorf("ordinary offline snapshot not retained correctly: %+v", row)
		}
	})
}

// This opt-in harness serves only the board API on synthetic machines, backed by a disposable Postgres database.
func TestWorkspaceBoardBrowserHarness(t *testing.T) {
	if os.Getenv("WORKSPACE_BOARD_QA") != "1" {
		t.Skip("manual isolated browser harness")
	}
	databaseURL := os.Getenv("WORKSPACE_BOARD_QA_DATABASE_URL")
	if databaseURL == "" {
		databaseURL = os.Getenv("PERSONA_TEST_DATABASE_URL")
	}
	database, err := db.Open(context.Background(), databaseURL, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	makeService := func() *Service {
		d := newBoardDevs()
		d.add("computer", func(_ context.Context, method string, p json.RawMessage) (any, error) {
			switch method {
			case "workspaces.list":
				return proto.WorkspacesResponse{Workspaces: []proto.Workspace{{ID: "design", Source: "herdr", SourceID: "design", Title: "Design", Cwd: "/projects/design", Available: true}, {ID: "api", Source: "herdr", SourceID: "api", Title: "API", Cwd: "/projects/api", Available: true}, {ID: "new", Source: "herdr", SourceID: "new", Title: "New project", Cwd: "/projects/new", Available: true}}}, nil
			case "workspace.resolve":
				var v struct {
					Path string `json:"path"`
				}
				_ = json.Unmarshal(p, &v)
				return proto.Workspace{ID: v.Path, Source: "directory", SourceID: v.Path, Title: "Bound directory", Cwd: v.Path, Available: true}, nil
			case "fs.stat":
				return map[string]any{"stats": []map[string]string{{"path": "/projects/design", "kind": "dir"}, {"path": "/projects/api", "kind": "dir"}}}, nil
			default:
				t.Errorf("metadata UI unexpectedly invoked %s", method)
				return nil, &rpc.Error{Code: "unsupported", Message: "harness does not run agents"}
			}
		})
		d.setSessions("computer", []proto.Session{{SessionID: "one", Cwd: "/projects/design", SpaceID: "design", SpaceName: "Design", Agent: "codex"}, {SessionID: "two", Cwd: "/projects/design", SpaceID: "design", SpaceName: "Design", Agent: "codex"}})
		d.add("offline", nil)
		s, _ := newBoardService(t, database, d)
		return s
	}
	initial, err := database.WorkspaceBoard(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(initial.Cards) == 0 {
		state := initial
		for _, item := range []struct{ id, mid, space, title, cwd, col string }{{"design", "computer", "design", "Design refresh", "/projects/design", "doing"}, {"api", "computer", "api", "API cleanup", "/projects/api", "todo"}, {"report", "offline", "report", "Report follow-up", "/projects/report", "review"}} {
			w := qualifyWorkspace(item.mid, proto.Workspace{Source: "herdr", SourceID: item.space})
			title := item.title
			state, err = workspaceboard.Apply(state, workspaceboard.Mutation{Action: "add_card", ID: item.id, MachineID: item.mid, WorkspaceID: w.ID, Source: "herdr", SourceID: item.space, Title: &title, Cwd: item.cwd, ColumnID: item.col})
			if err != nil {
				t.Fatal(err)
			}
		}
		if _, err = database.SaveWorkspaceBoard(context.Background(), initial.Revision, state); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.RWMutex
	// The hub's part: token "mock" is a full device, "mock-readonly" an answer-only one (the role the relay passes on).
	newHandler := func() http.Handler {
		svc := makeService()
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Header.Get("Authorization") {
			case "Bearer mock":
				r.Header.Set(RoleHeader, roleFull)
			case "Bearer mock-readonly":
				r.Header.Set(RoleHeader, roleAnswer)
			default:
				apierr.Write(w, http.StatusUnauthorized, errors.New("invalid token"))
				return
			}
			svc.ServeHTTP(w, r)
		})
	}
	handler := newHandler()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /_qa/restart", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		handler = newHandler()
		mu.Unlock()
		apierr.WriteJSON(w, map[string]bool{"restarted": true})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mu.RLock()
		current := handler
		mu.RUnlock()
		current.ServeHTTP(w, r)
	})
	listener, err := net.Listen("tcp", "127.0.0.1:18770")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	defer srv.Close()
	go srv.Serve(listener)
	if info := os.Getenv("WORKSPACE_BOARD_QA_INFO"); info != "" {
		raw, _ := json.Marshal(map[string]string{"url": "http://127.0.0.1:18770", "token": "mock"})
		if err := os.WriteFile(info, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Log("isolated board API ready on loopback port 18770")
	timer := time.NewTimer(20 * time.Minute)
	defer timer.Stop()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-timer.C:
			t.Fatal("browser harness deadline reached")
		case <-ticker.C:
			if _, err := os.Stat(os.Getenv("WORKSPACE_BOARD_QA_STOP")); err == nil {
				return
			}
		}
	}
}

// Count the persistence boundary, including a CAS conflict after the initial read.
type batchBoardStore struct {
	*memoryBoardStore
	saves atomic.Int32
	fail  error
}

func (s *batchBoardStore) SaveWorkspaceBoard(ctx context.Context, revision int64, next workspaceboard.State) (workspaceboard.State, error) {
	s.saves.Add(1)
	if s.fail != nil {
		return workspaceboard.State{}, s.fail
	}
	return s.memoryBoardStore.SaveWorkspaceBoard(ctx, revision, next)
}

func newBatchBoardStore() *batchBoardStore {
	s := &batchBoardStore{memoryBoardStore: newMemoryBoardStore()}
	for _, id := range []string{"a", "b", "c"} {
		s.state.Cards = append(s.state.Cards, workspaceboard.Card{ID: id, MachineID: "computer", WorkspaceID: id, Title: "Workspace " + id, Cwd: "/work/" + id, Source: "directory", ColumnID: "todo"})
	}
	return s
}

func TestWorkspaceBoardBatchSavesAndBroadcastsOnce(t *testing.T) {
	store := newBatchBoardStore()
	devices := newBoardDevs()
	var nodeCalls atomic.Int32
	devices.add("computer", func(context.Context, string, json.RawMessage) (any, error) {
		nodeCalls.Add(1)
		return nil, errors.New("batch must not call a node")
	})
	s, hub := newBoardService(t, store, devices)
	before := boardCall(s, "GET", "/api/v1/workspace-board", "", roleAnswer)
	if before.Code != 200 || !strings.Contains(before.Body.String(), `"batch_cards":true`) || !strings.Contains(before.Body.String(), `"can_write":false`) {
		t.Fatalf("capability/read-only response: %d %s", before.Code, before.Body)
	}
	body := `{"revision":0,"action":"batch_cards","changes":[{"id":"a","column_id":"done","pinned":true},{"id":"b","column_id":"done","before_id":"a","archived":true},{"id":"c","pinned":true}]}`
	response := boardCall(s, "POST", "/api/v1/workspace-board", body, roleFull)
	after := boardState(t, response)
	if !strings.Contains(response.Body.String(), `"batch_cards":true`) || after.Revision != 1 || store.saves.Load() != 1 {
		t.Fatalf("batch not one save: revision=%d saves=%d body=%s", after.Revision, store.saves.Load(), response.Body)
	}
	if after.Cards[1].ID != "b" || !after.Cards[1].Archived || after.Cards[1].ColumnID != "done" || after.Cards[2].ID != "a" || !after.Cards[2].Pinned || !after.Cards[0].Pinned {
		t.Fatalf("batch data: %+v", after)
	}
	hub.mu.Lock()
	events := append([]string(nil), hub.events...)
	hub.mu.Unlock()
	if !reflect.DeepEqual(events, []string{"workspace_board"}) || nodeCalls.Load() != 0 {
		t.Fatalf("side effects: events=%v node calls=%d", events, nodeCalls.Load())
	}
	// A replay cannot partially repeat the action or emit a second event.
	if got := boardCall(s, "POST", "/api/v1/workspace-board", body, roleFull); got.Code != 409 || store.saves.Load() != 1 {
		t.Fatalf("stale replay: %d %s saves=%d", got.Code, got.Body, store.saves.Load())
	}
	restarted, _ := newBoardService(t, store, nil)
	persisted := boardState(t, boardCall(restarted, "GET", "/api/v1/workspace-board", "", roleFull))
	if !reflect.DeepEqual(persisted, after) {
		t.Fatal("manager restart lost batch")
	}
}

func TestWorkspaceBoardBatchFailuresDoNotCommitOrBroadcast(t *testing.T) {
	valid := `{"revision":0,"action":"batch_cards","changes":[{"id":"a","archived":true},{"id":"b","pinned":true}]}`
	for _, tc := range []struct {
		name     string
		body     string
		role     string
		fail     error
		status   int
		attempts int32
	}{
		{"invalid middle", `{"revision":0,"action":"batch_cards","changes":[{"id":"a","archived":true},{"id":"missing","pinned":true},{"id":"c","pinned":true}]}`, roleFull, nil, 400, 0},
		{"unknown nested field", `{"revision":0,"action":"batch_cards","changes":[{"id":"a","action":"add_card","pinned":true}]}`, roleFull, nil, 400, 0},
		{"binding edit", `{"revision":0,"action":"batch_cards","changes":[{"id":"a","cwd":"/elsewhere","pinned":true}]}`, roleFull, nil, 400, 0},
		{"top-level field", `{"revision":0,"action":"batch_cards","id":"","changes":[{"id":"a","pinned":true}]}`, roleFull, nil, 400, 0},
		{"changes on single edit", `{"revision":0,"action":"update_card","id":"a","pinned":true,"changes":null}`, roleFull, nil, 400, 0},
		{"missing revision", `{"action":"batch_cards","changes":[{"id":"a","pinned":true}]}`, roleFull, nil, 400, 0},
		{"read only", valid, roleAnswer, nil, 403, 0},
		{"read conflict", strings.Replace(valid, `"revision":0`, `"revision":1`, 1), roleFull, nil, 409, 0},
		{"save conflict", valid, roleFull, db.ErrWorkspaceBoardConflict, 409, 1},
		{"store unavailable", valid, roleFull, errors.New("store unavailable"), 503, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newBatchBoardStore()
			store.fail = tc.fail
			original, _ := store.WorkspaceBoard(context.Background())
			s, hub := newBoardService(t, store, nil)
			response := boardCall(s, "POST", "/api/v1/workspace-board", tc.body, tc.role)
			if response.Code != tc.status || store.saves.Load() != tc.attempts {
				t.Fatalf("status=%d saves=%d: %s", response.Code, store.saves.Load(), response.Body)
			}
			after, _ := store.WorkspaceBoard(context.Background())
			hub.mu.Lock()
			events := len(hub.events)
			hub.mu.Unlock()
			if !reflect.DeepEqual(original, after) || events != 0 {
				t.Fatalf("failed batch committed or broadcast: %+v events=%d", after, events)
			}
		})
	}
}

func TestWorkspaceBoardBatchRequestBounds(t *testing.T) {
	store := newBatchBoardStore()
	store.state.Cards = nil
	changes := make([]map[string]any, workspaceboard.MaxBatchCards)
	// Long IDs make a legal full-board request exceed the old 64 KiB limit.
	for i := range workspaceboard.MaxBatchCards {
		id := fmt.Sprintf("%04d-%s", i, strings.Repeat("x", 80))
		store.state.Cards = append(store.state.Cards, workspaceboard.Card{ID: id, MachineID: "computer", WorkspaceID: id, Title: "Workspace", Cwd: fmt.Sprintf("/work/%d", i), Source: "directory", ColumnID: "todo"})
		changes[i] = map[string]any{"id": id, "column_id": "done", "archived": true}
	}
	body, _ := json.Marshal(map[string]any{"revision": 0, "action": "batch_cards", "changes": changes})
	if len(body) <= 64<<10 {
		t.Fatal("fixture no longer exercises the expanded batch limit")
	}
	s, _ := newBoardService(t, store, nil)
	result := boardState(t, boardCall(s, "POST", "/api/v1/workspace-board", string(body), roleFull))
	if result.Revision != 1 || len(result.Cards) != workspaceboard.MaxBatchCards || store.saves.Load() != 1 {
		t.Fatalf("maximum batch failed: revision=%d cards=%d saves=%d", result.Revision, len(result.Cards), store.saves.Load())
	}
	for _, body := range []string{
		`{"revision":1,"action":"batch_cards","changes":[]}` + strings.Repeat(" ", 4<<20),
		`{"revision":1,"action":"update_card","id":"a","pinned":true}` + strings.Repeat(" ", 64<<10),
	} {
		if response := boardCall(s, "POST", "/api/v1/workspace-board", body, roleFull); response.Code != 413 {
			t.Fatalf("oversized body status=%d: %s", response.Code, response.Body)
		}
	}
	if store.saves.Load() != 1 {
		t.Fatal("oversized body reached persistence")
	}
}

func TestWorkspaceCatalogFsStatFailureAndWindowsCwdKey(t *testing.T) {
	// node is the fake computer the cases share: workspaces.list answers list, workspace.resolve resolved (nil: the asked
	// path as a directory workspace), fs.stat stat(the asked paths) (nil: the call times out); other methods fail.
	node := func(list []proto.Workspace, resolved *proto.Workspace, stat func([]string) []map[string]string) func(context.Context, string, json.RawMessage) (any, error) {
		return func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			var req struct {
				Path  string   `json:"path"`
				Paths []string `json:"paths"`
			}
			_ = json.Unmarshal(raw, &req)
			switch method {
			case "workspaces.list":
				return proto.WorkspacesResponse{Workspaces: list}, nil
			case "workspace.resolve":
				if resolved != nil {
					return *resolved, nil
				}
				return proto.Workspace{ID: req.Path, Source: "directory", SourceID: req.Path, Title: "Dir", Cwd: req.Path, Available: true}, nil
			case "fs.stat":
				if stats := stat(req.Paths); stats != nil {
					return map[string]any{"stats": stats}, nil
				}
				return nil, context.DeadlineExceeded
			}
			return nil, errors.New("unexpected method: " + method)
		}
	}
	// setup is a manager whose one computer, id, answers with fn and runs sessions.
	setup := func(t *testing.T, id string, fn func(context.Context, string, json.RawMessage) (any, error), sessions ...proto.Session) (*memoryBoardStore, *Service) {
		store, d := newMemoryBoardStore(), newBoardDevs()
		s, _ := newBoardService(t, store, d)
		d.add(id, fn)
		d.setSessions(id, sessions) // none: as if never set
		return store, s
	}
	// catalog is the workspace list, discovered live (as discoverBoardCatalog asks) or from the snapshots alone.
	catalog := func(t *testing.T, s *Service, store workspaceBoardStore, cachedOnly bool) []proto.Workspace {
		t.Helper()
		if !cachedOnly {
			w := discoverBoardCatalog(s)
			var resp proto.WorkspacesResponse
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &resp) != nil {
				t.Fatalf("workspaces HTTP %d: %s", w.Code, w.Body)
			}
			return resp.Workspaces
		}
		req, err := http.NewRequest("GET", "/api/v1/workspaces", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := s.workspaceCatalog(req, store, true)
		if err != nil {
			t.Fatal(err)
		}
		rows, _ := resp["workspaces"].([]proto.Workspace)
		return rows
	}
	by := func(rows []proto.Workspace, key func(proto.Workspace) string) map[string]proto.Workspace {
		out := map[string]proto.Workspace{}
		for _, row := range rows {
			out[key(row)] = row
		}
		return out
	}
	t.Run("fs_stat_failure_preserves_bound_and_session_availability", func(t *testing.T) {
		kind := "dir" // what fs.stat says of every asked path; "" times it out
		_, s := setup(t, "laptop", node([]proto.Workspace{{ID: "herdr-1", Source: "herdr", SourceID: "herdr-1", Title: "Herdr", Cwd: "/work/herdr", Available: true}}, nil,
			func(paths []string) []map[string]string {
				if kind == "" {
					return nil
				}
				stats := make([]map[string]string, 0, len(paths))
				for _, p := range paths {
					stats = append(stats, map[string]string{"path": p, "kind": kind})
				}
				return stats
			}), proto.Session{SessionID: "sess-1", Cwd: "/work/sess-only", SpaceName: "Session Only"})
		// Bind both the herdr workspace and a directory-only workspace card.
		st := boardState(t, boardCall(s, "POST", "/api/v1/workspace-board", `{"revision":0,"action":"add_card","machine_id":"laptop","cwd":"/work/herdr","title":"Herdr Card","column_id":"todo"}`, roleFull))
		_ = boardState(t, boardCall(s, "POST", "/api/v1/workspace-board", fmt.Sprintf(`{"revision":%d,"action":"add_card","machine_id":"laptop","cwd":"/work/dir-only","title":"Dir Card","column_id":"todo"}`, st.Revision), roleFull))
		// Discovery; an fs.stat timeout after workspaces.list succeeded; a confirmed missing; a timeout again.
		all := []string{"/work/herdr", "/work/dir-only", "/work/sess-only"}
		var dirCardLastSeen string
		for i, step := range []struct {
			kind, why string
			cwds      []string
			want      bool
		}{
			{"dir", "initial discovery expected available with LastSeen", all, true},
			{"", "fs.stat error clobbered availability", all, true},
			{"missing", "confirmed missing directory stayed available", all, false},
			{"", "fs.stat error revived previously missing", all[1:], false},
		} {
			kind = step.kind
			got := by(catalog(t, s, nil, false), func(w proto.Workspace) string { return w.Cwd })
			for _, cwd := range step.cwds {
				if got[cwd].Available != step.want || (i == 0 && got[cwd].LastSeen == "") {
					t.Fatalf("%s: %s: %+v", step.why, cwd, got[cwd])
				}
			}
			if i == 0 {
				dirCardLastSeen = got["/work/dir-only"].LastSeen
			} else if i == 1 && got["/work/dir-only"].LastSeen != dirCardLastSeen {
				t.Fatalf("fs.stat error lost prior LastSeen for directory card: got %q want %q", got["/work/dir-only"].LastSeen, dirCardLastSeen)
			}
		}
	})

	t.Run("both_list_and_stat_failure_marks_unavailable", func(t *testing.T) {
		failAll := false
		_, s := setup(t, "laptop", func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			if failAll {
				return nil, context.DeadlineExceeded
			}
			return directoryNode(ctx, method, raw)
		}, proto.Session{SessionID: "sess-1", Cwd: "/work/sess-only", SpaceName: "Session Only"})
		_ = boardState(t, boardCall(s, "POST", "/api/v1/workspace-board", `{"revision":0,"action":"add_card","machine_id":"laptop","cwd":"/work/weather","title":"Weather","column_id":"todo"}`, roleFull))
		_ = discoverBoardCatalog(s)
		failAll = true
		for _, row := range catalog(t, s, nil, false) {
			if row.Available {
				t.Fatalf("entry stayed available when both workspaces.list and fs.stat failed: %+v", row)
			}
		}
	})

	t.Run("windows_cwd_case_mismatch_live_and_cached", func(t *testing.T) {
		store, s := setup(t, "win", node([]proto.Workspace{
			{ID: "app", Source: "herdr", SourceID: "app", Title: "App", Cwd: `C:\Users\dev\app`, Available: true},
			{ID: "gone", Source: "herdr", SourceID: "gone", Title: "Gone", Cwd: `C:\Users\dev\gone`, Available: true},
		}, &proto.Workspace{ID: "app", Source: "directory", SourceID: "app", Title: "App", Cwd: `C:\Users\Dev\App`, Available: true},
			func([]string) []map[string]string {
				return []map[string]string{{"path": `C:\Users\DEV\APP`, "kind": "dir"}, {"path": `C:\Users\DEV\SESS`, "kind": "dir"}, {"path": `C:\Users\DEV\GONE`, "kind": "missing"}}
			}), proto.Session{SessionID: "win-sess", Cwd: `C:/Users/dev/sess`, SpaceName: "Win Sess"})
		_ = boardState(t, boardCall(s, "POST", "/api/v1/workspace-board", `{"revision":0,"action":"add_card","machine_id":"win","cwd":"C:\\Users\\Dev\\App","title":"App","column_id":"todo"}`, roleFull))
		// Live, fs.stat answers in another Windows case with backslashes; cached, the card's Cwd ("c:/Users/Dev/App")
		// differs in case from the snapshot entry's ("c:/Users/dev/app").
		for _, cachedOnly := range []bool{false, true} {
			got := by(catalog(t, s, store, cachedOnly), func(w proto.Workspace) string { return workspaceboard.CwdKey(w.Cwd) })
			for key, want := range map[string]bool{"c:/users/dev/app": true, "c:/users/dev/sess": true, "c:/users/dev/gone": false} {
				if got[key].Available != want {
					t.Fatalf("cached %v: Windows workspace %s available %v on case mismatch, want %v: %+v", cachedOnly, key, !want, want, got[key])
				}
			}
		}
	})

	t.Run("cached_only_merges_multiple_entries_per_directory_with_or", func(t *testing.T) {
		store, s := setup(t, "laptop", directoryNode)
		raw, err := json.Marshal([]proto.Workspace{
			qualifyWorkspace("laptop", proto.Workspace{Source: "orca", SourceID: "ok", Title: "OK", Cwd: "/work/shared", Available: true}),
			qualifyWorkspace("laptop", proto.Workspace{Source: "herdr", SourceID: "failed", Title: "Failed", Cwd: "/work/shared", Available: false}),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveWorkspaceSnapshot(t.Context(), "laptop", raw); err != nil {
			t.Fatal(err)
		}
		bySource := by(catalog(t, s, store, true), func(w proto.Workspace) string { return w.Source })
		if !bySource["orca"].Available {
			t.Fatalf("later unavailable snapshot entry clobbered available entry at same directory: %+v", bySource)
		}
		if bySource["herdr"].Available {
			t.Fatalf("unavailable snapshot entry unexpectedly became available: %+v", bySource)
		}
	})
}
