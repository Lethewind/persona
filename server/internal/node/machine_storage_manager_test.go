//go:build linux || darwin

package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/managedworkspace"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/repomirrors"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

type storageIntegrationHost struct {
	*platformtest.FakeBase
	store *repositorystore.Store
}

func (h storageIntegrationHost) ManagerIdentity() string { return "example" }
func (h storageIntegrationHost) NamingSettings(context.Context) (workspacenaming.Rules, string, bool) {
	return workspacenaming.Defaults(), "UTC", true
}
func (h storageIntegrationHost) TaskTitle(context.Context, string) (string, error) {
	return "Review workspace usage", nil
}
func (h storageIntegrationHost) TaskRepositories(ctx context.Context, todo string, _ bool) (repository.TaskSet, error) {
	return h.store.TodoRepositories(ctx, todo)
}
func (h storageIntegrationHost) RepositoryCatalog(context.Context) (repository.Catalog, error) {
	return repository.Catalog{}, nil
}
func (h storageIntegrationHost) PrepareWithMirrors(ctx context.Context, req taskworkspace.Request, _ bool, prepare func(context.Context, taskworkspace.Request) (taskworkspace.Record, error)) (taskworkspace.Record, error) {
	return prepare(ctx, req)
}
func (h storageIntegrationHost) TaskStartOnWay(string) bool { return false }
func (h storageIntegrationHost) MirrorSource(context.Context, string) (repository.Identity, string, error) {
	return repository.Identity{}, "", errors.New("unexpected mirror source lookup")
}
func (h storageIntegrationHost) WriteRepositoryError(w http.ResponseWriter, err error) {
	http.Error(w, err.Error(), http.StatusBadRequest)
}
func TestMachineStoragePostgresAndGit(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	dsn, drop, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	database, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	st := repositorystore.New(database)
	streamingHerdr()
	stubProcesses(t, func(context.Context, string) (bool, error) { return false, nil })
	n, engine, _ := herdrNode(t)
	engine.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	platform := platformtest.NewBase(t)
	platform.SetStore(st)
	platform.SetDevices(assistantwire.Device{ID: "box", Reachable: true})
	host := storageIntegrationHost{platform, st}
	component, mirrors := managedworkspace.New(host), repomirrors.New(host)
	const todo, op = "todo_storage", "op_storage"
	now := time.Now().UTC().Truncate(time.Microsecond)
	web, api := workspaceRemote(t, "trunk"), workspaceRemote(t, "main")
	deep := filepath.Join(api, strings.Repeat("nested/", 65))
	if err := os.MkdirAll(deep, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deep, "data.txt"), []byte("Beyond the inventory depth budget\n"), 0600); err != nil {
		t.Fatal(err)
	}
	workspaceGit(t, api, "add", ".")
	workspaceGit(t, api, "commit", "-m", "Track a deeply nested file")
	if err := st.CreateTodo(ctx, db.TodoRow{ID: todo, Title: "Review workspace usage", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, taskworkspace.RetentionSettingKey, taskworkspace.RetentionSetting{Since: now, Override: "immediate"}); err != nil {
		t.Fatal(err)
	}
	var selectedCalls int
	var beforeEligibility func()
	platform.HandleCalls(func(ctx context.Context, _, method string, params any) (any, error) {
		if method == taskworkspace.MethodPrefix+taskworkspace.ReclaimPreviewMethod && beforeEligibility != nil {
			check := beforeEligibility
			beforeEligibility = nil
			check()
		}
		if method == taskworkspace.MethodPrefix+taskworkspace.ReclaimSelectedMethod {
			selectedCalls++
			if _, err := st.UpdateTodo(ctx, todo, nil, nil, new(false), time.Now()); !errors.Is(err, db.ErrTodoStateConflict) {
				t.Fatalf("reopen during a selected cleanup claim: %v", err)
			}
		}
		raw, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		return n.handle(ctx, method, raw)
	})
	plan := workspacePlan(t, resolved(t, n.home), repository.LayoutContainer, web, api)
	plan.Source.TodoID, plan.Source.MachineID, plan.Source.Repositories.TodoID = todo, "box", todo
	planned := workspacenaming.Resolve(plan.Source, plan.Node)
	if planned.Plan == nil {
		t.Fatalf("resolve fixture plan: %+v", planned)
	}
	ready := workspaceCall(t, n, "prepare", taskworkspace.Request{WorkspaceID: "ws_storage", OperationID: op, Plan: *planned.Plan})
	if ready.State != "ready" || len(ready.Repositories) != 2 {
		t.Fatalf("prepare fixture checkouts: %+v", ready)
	}
	// Record the prepared Node receipt as an existing operation. Local Git
	// URLs keep this fixture independent of external repository services.
	if err := st.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO task_workspace_operations (operation_id,todo_id,workspace_id,revision,record)
			VALUES ($1,$2,$3,$4,$5)`, op, todo, ready.WorkspaceID, ready.Revision, ready)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mirror := repoMirrorCall[repository.MirrorInfo](t, n, repository.MethodRepoMirrorEnsure, repository.MirrorEnsureRequest{
		RepoID: "web", Identity: testRepoIdentity(t, "web"), CloneURL: web,
	})
	if _, err := st.UpsertRepoMirrorConfig(ctx, repository.RepoMirrorRecord{
		MachineID: "box", RepoID: "web", Enabled: true, AutoSync: true, SyncIntervalMinutes: 30, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	component.RegisterRoutes(func(pattern string, handler http.HandlerFunc) { mux.Handle(pattern, handler) }, nil, nil, nil, mirrors)
	post := func(machine string, body proto.StorageReclaimRequest) *httptest.ResponseRecorder {
		t.Helper()
		raw, _ := json.Marshal(body)
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/machines/"+machine+"/storage/reclaim", bytes.NewReader(raw))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	preview := func() proto.MachineGitStorageReport {
		t.Helper()
		w := post("box", proto.StorageReclaimRequest{DryRun: true, MirrorAction: repository.RepoMirrorDisabled})
		var rep proto.MachineGitStorageReport
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &rep) != nil {
			t.Fatalf("preview: %d %s", w.Code, w.Body)
		}
		return rep
	}
	confirm := func(items ...repository.StorageResource) proto.StorageReclaimRequest {
		t.Helper()
		out := proto.StorageReclaimRequest{Confirm: true}
		for _, item := range items {
			if item.PreviewToken == "" || !item.CanReclaim {
				t.Fatalf("item cannot be confirmed: %+v", item)
			}
			out.Selections = append(out.Selections, proto.StorageReclaimSelection{ResourceID: item.ResourceID, PreviewToken: item.PreviewToken})
		}
		return out
	}
	results := func(req proto.StorageReclaimRequest) []repository.StorageRemoval {
		t.Helper()
		w := post("box", req)
		var report proto.StorageReclaimReport
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &report) != nil || len(report.Items) != len(req.Selections) {
			t.Fatalf("confirm: %d %s", w.Code, w.Body)
		}
		return report.Items
	}
	setClosed := func(done bool, at time.Time) {
		t.Helper()
		if _, err := st.UpdateTodo(ctx, todo, nil, nil, &done, at); err != nil {
			t.Fatal(err)
		}
	}
	open := preview()
	if len(open.ManagedWorktrees) != 2 || open.ManagedWorktrees[0].TaskTitle != "Review workspace usage" || open.ManagedWorktrees[0].TaskStatus != repository.StorageTaskOpen ||
		open.ManagedWorktrees[0].SkipReason != "task_open" || open.ManagedWorktrees[0].PreviewToken != "" ||
		len(open.RepoMirrors) != 1 || open.RepoMirrors[0].MirrorConfig == nil || !open.RepoMirrors[0].MirrorConfig.AutoSync {
		t.Fatalf("Manager inventory on open task: %+v", open)
	}
	if _, err := st.UpsertRepoMirrorConfig(ctx, repository.RepoMirrorRecord{
		MachineID: "box", RepoID: "web", Enabled: true, SyncIntervalMinutes: 30, UpdatedAt: now.Add(time.Microsecond),
	}); err != nil {
		t.Fatal(err)
	}
	if stale := results(confirm(open.RepoMirrors[0]))[0]; stale.Removed || stale.SkipReason != "resource_changed" || localws.StoragePathMissing(mirror.Path) {
		t.Fatalf("mirror configuration changed after preview: %+v", stale)
	}
	removedMirror := results(confirm(preview().RepoMirrors[0]))[0]
	record, err := st.RepoMirror(ctx, "box", "web")
	if !removedMirror.Removed || removedMirror.MirrorAction != repository.RepoMirrorDisabled || removedMirror.FreedBytes == nil ||
		!localws.StoragePathMissing(mirror.Path) || err != nil || record == nil || record.Enabled {
		t.Fatalf("disable and release cache: result=%+v config=%+v err=%v", removedMirror, record, err)
	}
	setClosed(true, now.Add(time.Microsecond))
	changed := ready.Repositories[0]
	beforeEligibility = func() {
		workspaceGit(t, changed.Path, "config", "user.name", "Example")
		workspaceGit(t, changed.Path, "config", "user.email", "me@example.com")
		if err := os.WriteFile(filepath.Join(changed.Path, "file.txt"), []byte("New measured checkout contents\n"), 0600); err != nil {
			t.Fatal(err)
		}
		workspaceGit(t, changed.Path, "commit", "-am", "Change checkout between inventory and eligibility")
		workspaceGit(t, changed.Path, "push", "origin", "HEAD:refs/heads/"+changed.TaskBranch)
	}
	between := preview()
	changedAt := slices.IndexFunc(between.ManagedWorktrees, func(r repository.StorageResource) bool { return r.Path == changed.Path })
	if changedAt < 0 || !between.Partial || between.ManagedWorktrees[changedAt].SkipReason != "resource_changed" ||
		between.ManagedWorktrees[changedAt].CanReclaim || between.ManagedWorktrees[changedAt].PreviewToken != "" {
		t.Fatalf("preview mixed a checkout estimate with a newer HEAD: %+v", between)
	}
	closed := preview()
	if !closed.Partial || !closed.ManagedWorktrees[changedAt].SizePartial || closed.ManagedWorktrees[changedAt].EstimatedBytes == 0 ||
		closed.ManagedWorktrees[changedAt].TaskStatus != repository.StorageTaskClosed {
		t.Fatalf("preview omitted the checkout's partial size: %+v", closed)
	}
	stale := confirm(closed.ManagedWorktrees...)
	if w := post("elsewhere", stale); w.Code != http.StatusConflict {
		t.Fatalf("cross-machine preview replay = %d: %s", w.Code, w.Body)
	}
	tampered := confirm(closed.ManagedWorktrees...)
	tampered.Selections[0].PreviewToken = tampered.Selections[1].PreviewToken
	if w := post("box", tampered); w.Code != http.StatusConflict {
		t.Fatalf("unpreviewed resource/identity pair = %d: %s", w.Code, w.Body)
	}
	setClosed(false, now.Add(2*time.Microsecond))
	if got := results(stale); got[0].SkipReason != "task_open" || got[0].Removed || selectedCalls != 0 ||
		!got[changedAt].SizePartial || got[changedAt].EstimatedBytes != closed.ManagedWorktrees[changedAt].EstimatedBytes {
		t.Fatalf("reopened task got to the Node: %+v", got)
	}
	setClosed(true, now.Add(3*time.Microsecond))
	if got := results(stale); got[0].SkipReason != "resource_changed" || selectedCalls != 0 {
		t.Fatalf("old close generation got to the Node: %+v", got)
	}
	fresh := preview()
	member := ready.Repositories[1]
	workspaceGit(t, member.Path, "config", "user.name", "Example")
	workspaceGit(t, member.Path, "config", "user.email", "me@example.com")
	workspaceGit(t, member.Path, "commit", "--allow-empty", "-m", "Keep the new local commit")
	got := results(confirm(fresh.ManagedWorktrees...))
	at := slices.IndexFunc(fresh.ManagedWorktrees, func(r repository.StorageResource) bool { return string(r.RepoID) == member.RepoID })
	if at < 0 || got[at].Removed || got[at].SkipReason != "resource_changed" || !got[1-at].Removed || selectedCalls != 1 ||
		!got[1-at].SizePartial || got[1-at].EstimatedBytes != fresh.ManagedWorktrees[1-at].EstimatedBytes {
		t.Fatalf("per-member result: %+v", got)
	}
	saved, err := st.TaskWorkspace(ctx, todo, op)
	if err != nil || saved.ReclaimClaim != nil || saved.State != "cancelled" || !saved.Repositories[0].Removed || saved.Repositories[1].Removed {
		t.Fatalf("partial progress in Postgres: %+v %v", saved, err)
	}
	platform.SetDevices(assistantwire.Device{ID: "box"})
	offline := preview()
	if !offline.Partial || offline.Unavailable != "node_unavailable" || len(offline.RepoMirrors) != 1 ||
		offline.RepoMirrors[0].SkipReason != "node_unavailable" || offline.RepoMirrors[0].MirrorPresence != "" ||
		offline.RepoMirrors[0].PreviewToken != "" || selectedCalls != 1 {
		t.Fatalf("offline storage: %+v", offline)
	}
}
