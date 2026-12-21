//go:build linux || darwin

package node

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/taskworkspace/local/managedworkspace"
)

// nodeStoreRequest is sharedStoreRequest with the plan n resolves, as the Manager sends it back: n's home as n spells
// it and the workspace paths as they are on disk, which differ where the home is under a link (/tmp on macOS).
func nodeStoreRequest(t *testing.T, n *Node, upstream, name, branch string) taskworkspace.Request {
	t.Helper()
	req := sharedStoreRequest(t, n.home, upstream, name, branch)
	own := n.localWorkspace().ResolveWorkspacePlan(req.Plan.Source).Plan
	if own == nil {
		t.Fatalf("node did not resolve %s's plan", name)
	}
	req.Plan = *own
	return req
}
func gitStorageReport(t *testing.T, n *Node) proto.MachineGitStorageReport {
	t.Helper()
	return repoMirrorCall[proto.MachineGitStorageReport](t, n, proto.MethodMachineGitStorage, struct{}{})
}
func TestMachineGitStorageInventoryOwnsAndCountsStoresOnce(t *testing.T) {
	upstream := workspaceRemote(t, "trunk")
	n, _, _, first := reclaimWorkspace(t, repository.LayoutRoot, upstream)
	second := workspaceCall(t, n, "prepare", nodeStoreRequest(t, n, upstream, "second", ""))
	legacy := sharedStoreRequest(t, n.home, upstream, "legacy_inventory", "")
	seedLegacyWorkspace(t, n, legacy, nil)
	private := workspaceCall(t, n, "prepare", legacy)
	if second.State != "ready" || private.State != "ready" {
		t.Fatalf("fixture operations not ready: %v %v", second.Error, private.Error)
	}
	privateCommon := private.Repositories[0].CommonDir
	if removed := workspaceCall(t, n, "cleanup", legacy); removed.State != "removed" || !slices.Contains(removed.Cleanup.RetainedPaths, privateCommon) {
		t.Fatalf("legacy cleanup: %+v", removed)
	}
	common := first.Repositories[0].CommonDir
	unknown := filepath.Join(n.home, "task-todo_unknown")
	workspaceGit(t, common, "worktree", "add", "-b", "unknown", unknown, first.Repositories[0].ResolvedCommit)
	mirror := repoMirrorCall[repository.MirrorInfo](t, n, repository.MethodRepoMirrorEnsure, repository.MirrorEnsureRequest{
		RepoID: "web", Identity: testRepoIdentity(t, "web"), CloneURL: upstream,
	})
	report := gitStorageReport(t, n)
	if report.Partial || len(report.ManagedWorktrees) != 3 || len(report.ObjectStores) != 2 || len(report.RepoMirrors) != 1 {
		t.Fatalf("inventory: %+v", report)
	}
	var sharedID repository.StorageResourceID
	var sum int64
	for _, store := range report.ObjectStores {
		sum += store.EstimatedBytes
		if store.EstimatedBytes <= 0 || store.RetainedRefs != repository.StoragePresent || store.RetainedObjects != repository.StoragePresent {
			t.Fatalf("store usage or refs missing: %+v", store)
		}
		switch store.Kind {
		case repository.StorageSharedStore:
			if store.Path != common || store.ActiveWorktrees == nil || *store.ActiveWorktrees != 3 {
				t.Fatalf("shared store: %+v", store)
			}
			sharedID = store.ResourceID
		case repository.StoragePrivateStore:
			if store.Path != privateCommon || store.SkipReason != "retained_refs" || store.ActiveWorktrees == nil || *store.ActiveWorktrees != 0 {
				t.Fatalf("private store: %+v", store)
			}
		default:
			t.Fatalf("unexpected store: %+v", store)
		}
	}
	if sum != report.ObjectStoreBytes {
		t.Fatalf("store total = %d, want %d", report.ObjectStoreBytes, sum)
	}
	for _, checkout := range report.ManagedWorktrees {
		if checkout.ObjectStoreID != sharedID || checkout.Path == unknown && (checkout.SkipReason != "unknown_ownership" || checkout.CanReclaim) {
			t.Fatalf("checkout: %+v", checkout)
		}
	}
	wantCheckoutBytes, _ := localws.StorageSize(t.Context(), first.Repositories[0].Path)
	secondBytes, _ := localws.StorageSize(t.Context(), second.Repositories[0].Path)
	if wantCheckoutBytes+secondBytes != report.CheckoutBytes {
		t.Fatalf("checkout total = %d, want %d", report.CheckoutBytes, wantCheckoutBytes+secondBytes)
	}
	item := report.RepoMirrors[0]
	if item.Path != mirror.Path || item.MirrorPresence != repository.StoragePresent || item.ActiveWorktrees == nil || *item.ActiveWorktrees != 0 || item.ExpectedVersion == "" ||
		item.MirrorLastSyncedAt.IsZero() || report.MirrorBytes <= 0 {
		t.Fatalf("mirror storage: %+v", item)
	}
	res := repoMirrorCall[repository.MirrorRemoveResponse](t, n, repository.MethodRepoMirrorRemoveConfirmed, item.StorageTarget)
	if !res.Removed || res.MeasuredFreedBytes == nil {
		t.Fatalf("mirror removal with unrelated active tasks: %+v", res)
	}
	workspaceGit(t, first.Repositories[0].Path, "status", "--porcelain")
	workspaceGit(t, second.Repositories[0].Path, "status", "--porcelain")
}
func previewNodeStorage(t *testing.T, n *Node, req taskworkspace.Request, items ...repository.StorageTarget) []repository.StorageTarget {
	t.Helper()
	req.Reclaim = &taskworkspace.ReclaimRequest{Targets: items}
	path, before := workspaceJournalAt(t, n, req.WorkspaceID)
	got := workspaceCall(t, n, taskworkspace.ReclaimPreviewMethod, req)
	_, after := workspaceJournalAt(t, n, req.WorkspaceID)
	if before.Revision != after.Revision {
		t.Fatalf("preview changed receipt %s from %d to %d", path, before.Revision, after.Revision)
	}
	if got.Error != nil || len(got.StoragePreview) != len(items) {
		t.Fatalf("storage preview: %+v", got)
	}
	targets := make([]repository.StorageTarget, len(items))
	for i, item := range got.StoragePreview {
		if item.SkipReason != "" || item.PhysicalIdentity == "" || item.ExpectedVersion == "" {
			t.Fatalf("unsafe preview item: %+v", item)
		}
		targets[i] = item.StorageTarget
	}
	return targets
}
func TestMachineStorageSelectedReclaimOnlyRemovesConfirmedSafeMembers(t *testing.T) {
	upstream := workspaceRemote(t, "trunk")
	n, _, req, ready := reclaimWorkspace(t, repository.LayoutContainer, upstream, workspaceRemote(t, "main"))
	first, second := ready.Repositories[0], ready.Repositories[1]
	j := ready
	targets := previewNodeStorage(t, n, req, localws.CheckoutStorageTarget(&j, &first), localws.CheckoutStorageTarget(&j, &second))
	outside := filepath.Join(ready.Plan.RootPath, "notes.txt")
	if err := os.WriteFile(outside, []byte("Keep notes outside the checkouts\n"), 0600); err != nil {
		t.Fatal(err)
	}
	req.Reclaim.Targets = targets
	refused := workspaceCall(t, n, taskworkspace.ReclaimSelectedMethod, req)
	if len(refused.StorageRemovals) != 2 || slices.ContainsFunc(refused.StorageRemovals, func(removal repository.StorageRemoval) bool {
		return removal.Removed || removal.SkipReason != "dirty_files"
	}) || localws.StoragePathMissing(first.Path) || localws.StoragePathMissing(second.Path) || localws.StoragePathMissing(outside) {
		t.Fatalf("container with files outside the checkouts: %+v", refused)
	}
	if err := os.Remove(outside); err != nil {
		t.Fatal(err)
	}
	req.Reclaim.Attempt++
	targets = previewNodeStorage(t, n, req, localws.CheckoutStorageTarget(&j, &first), localws.CheckoutStorageTarget(&j, &second))
	newRequest := nodeStoreRequest(t, n, upstream, "after_preview", "")
	newCheckout := workspaceCall(t, n, "prepare", newRequest).Repositories[0].Path
	sharedLink := filepath.Join(n.home, "linked-file")
	if err := os.Link(filepath.Join(first.Path, "file.txt"), sharedLink); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(second.Path, "file.txt"), []byte("uncommitted\n"), 0600); err != nil {
		t.Fatal(err)
	}
	req.Reclaim.Targets = targets
	got := workspaceCall(t, n, taskworkspace.ReclaimSelectedMethod, req)
	if got.ReclaimAttempt != req.Reclaim.Attempt || got.Cleanup == nil || got.Cleanup.Removed ||
		len(got.StorageRemovals) != 2 || !got.StorageRemovals[0].Removed || got.StorageRemovals[0].FreedBytes == nil ||
		got.StorageRemovals[0].ObjectStorePresence != repository.StoragePresent ||
		got.StorageRemovals[1].Removed || got.StorageRemovals[1].SkipReason != "dirty_files" {
		t.Fatalf("partial reclaim: %+v", got)
	}
	if !localws.StoragePathMissing(first.Path) || localws.StoragePathMissing(second.Path) || localws.StoragePathMissing(newCheckout) || localws.StoragePathMissing(sharedLink) {
		t.Fatal("reclaim changed a path outside the eligible selection")
	}
	if branch := workspaceGit(t, first.CommonDir, "rev-parse", "refs/heads/"+first.TaskBranch); branch == "" {
		t.Fatal("retained branch disappeared")
	}
	workspaceGit(t, second.Path, "restore", "file.txt")
	req.Reclaim.Targets = previewNodeStorage(t, n, req, localws.CheckoutStorageTarget(&j, &second))
	req.Reclaim.Attempt++
	got = workspaceCall(t, n, taskworkspace.ReclaimSelectedMethod, req)
	if got.State != "removed" || !got.StorageRemovals[0].Removed || !got.StorageRemovals[0].ContainerRemoved ||
		got.StorageRemovals[0].ContainerFreedBytes == nil || !localws.StoragePathMissing(req.Plan.RootPath) {
		t.Fatalf("partial reclaim retry: %+v", got)
	}
	if localws.StoragePathMissing(newCheckout) {
		t.Fatal("retry widened to a later checkout")
	}
}
func TestMachineStorageRemovesEmptyWorkspaceAndLegacyPrivateStore(t *testing.T) {
	upstream := workspaceRemote(t, "trunk")
	n, _, req, ready := reclaimWorkspace(t, repository.LayoutContainer)
	note := filepath.Join(ready.Plan.RootPath, "notes.txt")
	content := []byte("Keep the workspace notes\n")
	if err := os.WriteFile(note, content, 0600); err != nil {
		t.Fatal(err)
	}
	report := gitStorageReport(t, n)
	if len(report.ManagedWorktrees) != 1 || report.ManagedWorktrees[0].Kind != repository.StorageEmptyWorkspace ||
		report.ManagedWorktrees[0].Path != ready.Plan.RootPath || report.Partial ||
		report.ManagedWorktrees[0].EstimatedBytes != int64(len(content)) || report.CheckoutBytes != int64(len(content)) {
		t.Fatalf("empty container inventory: %+v", report)
	}
	req.Reclaim.Targets = []repository.StorageTarget{report.ManagedWorktrees[0].StorageTarget}
	if got := workspaceCall(t, n, taskworkspace.ReclaimPreviewMethod, req); len(got.StoragePreview) != 1 ||
		got.StoragePreview[0].SkipReason != "dirty_files" || localws.StoragePathMissing(note) {
		t.Fatalf("container with notes: %+v", got)
	}
	if err := os.Remove(note); err != nil {
		t.Fatal(err)
	}
	report = gitStorageReport(t, n)
	req.Reclaim.Targets = previewNodeStorage(t, n, req, report.ManagedWorktrees[0].StorageTarget)
	if got := workspaceCall(t, n, taskworkspace.ReclaimSelectedMethod, req); got.State != "removed" ||
		len(got.StorageRemovals) != 1 || got.StorageRemovals[0].FreedBytes == nil || !localws.StoragePathMissing(ready.Plan.RootPath) {
		t.Fatalf("remove empty workspace: %+v", got)
	}
	legacy := sharedStoreRequest(t, n.home, upstream, "legacy_empty", "")
	seedLegacyWorkspace(t, n, legacy, nil)
	prepared := workspaceCall(t, n, "prepare", legacy)
	legacy.Reclaim = &taskworkspace.ReclaimRequest{Attempt: 10}
	removed := workspaceCall(t, n, taskworkspace.ReclaimMethod, legacy)
	common := prepared.Repositories[0].CommonDir
	if removed.State != "removed" || !slices.Contains(removed.Cleanup.RetainedPaths, common) {
		t.Fatalf("legacy checkout reclaim: %+v", removed)
	}
	// The repository owner has already removed the refs and pruned the
	// objects. Storage only removes the resulting orphaned empty repository.
	for ref := range strings.FieldsSeq(workspaceGit(t, common, "for-each-ref", "--format=%(refname)")) {
		workspaceGit(t, common, "update-ref", "-d", ref)
	}
	workspaceGit(t, common, "prune", "--expire=now")
	report = gitStorageReport(t, n)
	if len(report.ObjectStores) != 1 || report.ObjectStores[0].Kind != repository.StoragePrivateStore || report.ObjectStores[0].SkipReason != "" ||
		report.ObjectStores[0].RetainedRefs != repository.StorageAbsent || report.ObjectStores[0].RetainedObjects != repository.StorageAbsent {
		t.Fatalf("empty private store inventory: %+v", report.ObjectStores)
	}
	legacy.Reclaim.Targets = previewNodeStorage(t, n, legacy, report.ObjectStores[0].StorageTarget)
	legacy.Reclaim.Attempt++
	got := workspaceCall(t, n, taskworkspace.ReclaimSelectedMethod, legacy)
	if len(got.StorageRemovals) != 1 || !got.StorageRemovals[0].Removed || !localws.StoragePathMissing(common) ||
		slices.Contains(got.Cleanup.RetainedPaths, common) {
		t.Fatalf("remove orphaned private store: %+v", got)
	}
}
func TestMachineStorageMirrorConfirmationRechecksGit(t *testing.T) {
	upstream := workspaceRemote(t, "trunk")
	n, _, _, _ := reclaimWorkspace(t, repository.LayoutContainer)
	req := repository.MirrorEnsureRequest{RepoID: "web", Identity: testRepoIdentity(t, "web"), CloneURL: upstream}
	info := repoMirrorCall[repository.MirrorInfo](t, n, repository.MethodRepoMirrorEnsure, req)
	target := gitStorageReport(t, n).RepoMirrors[0].StorageTarget
	linked := filepath.Join(n.home, "linked-to-mirror")
	workspaceGit(t, info.Path, "worktree", "add", "--detach", linked, "HEAD")
	if got := repoMirrorCall[repository.MirrorRemoveResponse](t, n, repository.MethodRepoMirrorRemoveConfirmed, target); got.Removed ||
		got.SkipReason != "registered_worktrees" || localws.StoragePathMissing(linked) {
		t.Fatalf("mirror acquired a linked checkout after preview: %+v", got)
	}
	workspaceGit(t, info.Path, "worktree", "remove", linked)
	target = gitStorageReport(t, n).RepoMirrors[0].StorageTarget
	workspaceGit(t, upstream, "commit", "--allow-empty", "-m", "Refresh after preview")
	req.Force = true
	repoMirrorCall[repository.MirrorInfo](t, n, repository.MethodRepoMirrorEnsure, req)
	if got := repoMirrorCall[repository.MirrorRemoveResponse](t, n, repository.MethodRepoMirrorRemoveConfirmed, target); got.Removed ||
		got.SkipReason != "resource_changed" || localws.StoragePathMissing(info.Path) {
		t.Fatalf("mirror changed after preview: %+v", got)
	}
}
func TestMachineStorageSelectedReclaimRejectsReplacementAndNewHead(t *testing.T) {
	for _, change := range []string{"path", "head", "process"} {
		t.Run(change, func(t *testing.T) {
			n, _, req, ready := reclaimWorkspace(t, repository.LayoutRoot, workspaceRemote(t, "trunk"))
			r := ready.Repositories[0]
			original := r.Path
			target := localws.CheckoutStorageTarget(&ready, &r)
			req.Reclaim.Targets = previewNodeStorage(t, n, req, target)
			want := "resource_changed"
			switch change {
			case "path":
				original += ".moved"
				if err := os.Rename(r.Path, original); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(r.Path, 0700); err != nil {
					t.Fatal(err)
				}
				want = "identity_mismatch"
			case "head":
				workspaceGit(t, r.Path, "config", "user.name", "Example")
				workspaceGit(t, r.Path, "config", "user.email", "me@example.com")
				workspaceGit(t, r.Path, "commit", "--allow-empty", "-m", "Commit after preview")
				preview := req
				preview.Reclaim = &taskworkspace.ReclaimRequest{Targets: []repository.StorageTarget{target}}
				if got := workspaceCall(t, n, taskworkspace.ReclaimPreviewMethod, preview); got.StoragePreview[0].SkipReason != "unpushed_commits" {
					t.Fatalf("preview accepted an undelivered commit: %+v", got)
				}
			case "process":
				stubProcesses(t, func(context.Context, string) (bool, error) { return true, nil })
				want = "busy_process"
			}
			got := workspaceCall(t, n, taskworkspace.ReclaimSelectedMethod, req)
			if len(got.StorageRemovals) != 1 || got.StorageRemovals[0].Removed || got.StorageRemovals[0].SkipReason != want ||
				localws.StoragePathMissing(r.Path) || localws.StoragePathMissing(original) {
				t.Fatalf("changed target: %+v, want %s", got, want)
			}
		})
	}
}
func TestMachineStorageRemovesOnlyEmptyOwnedStores(t *testing.T) {
	upstream := workspaceRemote(t, "trunk")
	n, _, _, _ := reclaimWorkspace(t, repository.LayoutRoot, upstream)
	control, err := n.localWorkspace().ControlDir("task-workspaces")
	if err != nil {
		t.Fatal(err)
	}
	common := managedworkspace.StorePath(control, "empty")
	if err := os.MkdirAll(common, 0700); err != nil {
		t.Fatal(err)
	}
	workspaceGit(t, common, "init", "--bare", "--template=", ".")
	workspaceGit(t, common, "config", "persona.repositoryIdentity", taskworkspace.Hash(testRepoIdentity(t, "empty")))
	report := gitStorageReport(t, n)
	at := slices.IndexFunc(report.ObjectStores, func(r repository.StorageResource) bool { return r.Path == common })
	if at < 0 || report.ObjectStores[at].SkipReason != "" || report.ObjectStores[at].ExpectedVersion == "" {
		t.Fatalf("empty store: %+v", report.ObjectStores)
	}
	target := report.ObjectStores[at].StorageTarget
	workspaceGit(t, common, "fetch", upstream, "trunk:refs/heads/retained")
	first := repoMirrorCall[repository.StorageRemoval](t, n, repository.MethodReclaimSharedStore, target)
	if first.Removed || first.SkipReason != "retained_refs" {
		t.Fatalf("shared store with a retained branch: %+v", first)
	}
	workspaceGit(t, common, "update-ref", "-d", "refs/heads/retained")
	second := repoMirrorCall[repository.StorageRemoval](t, n, repository.MethodReclaimSharedStore, target)
	if second.Removed || second.SkipReason != "retained_objects" {
		t.Fatalf("shared store with unreferenced objects: %+v", second)
	}
	workspaceGit(t, common, "prune", "--expire=now")
	report = gitStorageReport(t, n)
	at = slices.IndexFunc(report.ObjectStores, func(r repository.StorageResource) bool { return r.Path == common })
	third := repoMirrorCall[repository.StorageRemoval](t, n, repository.MethodReclaimSharedStore, report.ObjectStores[at].StorageTarget)
	if !third.Removed || third.FreedBytes == nil || !localws.StoragePathMissing(common) {
		t.Fatalf("empty shared store: %+v", third)
	}
}
func TestMachineStorageInventoryReportsTruncation(t *testing.T) {
	home := workspaceTemp(t)
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	for i := range proto.StorageInventoryLimit + 1 {
		dir := filepath.Join(n.dir, "repos", "repo"+strconv.Itoa(i)+".git")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	report := gitStorageReport(t, n)
	if !report.Partial || len(report.RepoMirrors) != proto.StorageInventoryLimit {
		t.Fatalf("bounded mirror report = %d items, partial=%v", len(report.RepoMirrors), report.Partial)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, partial := localws.StorageSize(ctx, n.dir); !partial {
		t.Fatal("a cancelled scan reported a complete size")
	}
}
func TestMachineStorageLegacyWorktreePruneOnlyRemovesMetadata(t *testing.T) {
	home, repo := workspaceTemp(t), workspaceRemote(t, "trunk")
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	root := filepath.Join(home, "worktrees")
	live, stale := filepath.Join(root, "live"), filepath.Join(root, "stale")
	workspaceGit(t, repo, "worktree", "add", "-b", "live", live)
	workspaceGit(t, repo, "worktree", "add", "-b", "stale", stale)
	if err := os.RemoveAll(stale); err != nil {
		t.Fatal(err)
	}
	workspaceGit(t, repo, "config", "gc.worktreePruneExpire", "now")
	req := proto.StorageCleanupParams{Targets: []string{proto.StorageTargetGitWorktreesPrune}, DryRun: true}
	probe := repoMirrorCall[proto.StorageCleanupResult](t, n, proto.MethodMachineStorageCleanup, req)
	if len(probe.Items) != 1 || probe.Items[0].Status != proto.StorageCleanupPreview ||
		localws.StoragePathMissing(filepath.Join(repo, ".git", "worktrees", "stale")) {
		t.Fatalf("old preview pruned metadata: %+v", probe)
	}
	newPath := filepath.Join(root, "after-preview")
	workspaceGit(t, repo, "worktree", "add", "-b", "after-preview", newPath)
	req.DryRun, req.Confirm = false, true
	got := repoMirrorCall[proto.StorageCleanupResult](t, n, proto.MethodMachineStorageCleanup, req)
	if len(got.Items) != 1 || got.Items[0].Status != proto.StorageCleanupCleaned ||
		!localws.StoragePathMissing(filepath.Join(repo, ".git", "worktrees", "stale")) ||
		localws.StoragePathMissing(filepath.Join(live, "file.txt")) || localws.StoragePathMissing(filepath.Join(newPath, "file.txt")) {
		t.Fatalf("old prune touched a live checkout or kept stale metadata: %+v", got)
	}
}
