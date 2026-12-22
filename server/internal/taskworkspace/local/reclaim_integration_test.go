//go:build linux || darwin

package local

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/taskworkspace/local/managedworkspace"
)

func reclaimLocalFixture(t *testing.T) (*Service, string, taskworkspace.Record, taskworkspace.Request) {
	t.Helper()
	home := workspaceTemp(t)
	s := testService(&Service{home: home, dir: filepath.Join(home, ".persona")})
	s.host = reclaimHost{}
	repo := initLocalTestRepo(t, "trunk")
	ready, req := executeLocalPrepare(t, t.Context(), s, repo)
	if ready.Error != nil || ready.State != "ready" {
		t.Fatalf("prepare: %+v", ready.Error)
	}
	return s, repo, ready, req
}

func reclaimCall(t *testing.T, s *Service, method string, req taskworkspace.Request) taskworkspace.Record {
	t.Helper()
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.Execute(t.Context(), method, raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	return out.(taskworkspace.Record)
}

func TestReclaimLocalRequiresOriginalPrimaryBranch(t *testing.T) {
	s, repo, ready, req := reclaimLocalFixture(t)
	r := ready.Repositories[0]
	workspaceGit(t, r.Path, "commit", "--allow-empty", "-m", "Local work")
	head := strings.TrimSpace(workspaceGit(t, r.Path, "rev-parse", "HEAD"))
	workspaceGit(t, repo, "remote", "add", "origin", repo)
	id := testRepoIdentity(t, "web")
	req.Reclaim = &taskworkspace.ReclaimRequest{Merges: []taskworkspace.MergeProof{{
		Repository: id, PRURL: id.CanonicalURL + "/pull/1", HeadOID: repository.CommitOID(head),
		ResultOID: repository.CommitOID(r.ResolvedCommit), MergedAt: time.Now(),
	}}}
	check := func(reason string) {
		t.Helper()
		req.Reclaim.Attempt++
		got := reclaimCall(t, s, taskworkspace.ReclaimMethod, req)
		if got.Error == nil || got.Error.Code != reason || got.Cleanup != nil || StoragePathMissing(r.Path) {
			t.Fatalf("expected retention %s, got %+v", reason, got)
		}
	}
	// An unrelated delivery proof cannot rescue a rewound primary branch.
	workspaceGit(t, repo, "reset", "--hard", "HEAD~1")
	check("worktree_unmerged")
	workspaceGit(t, repo, "reset", "--hard", r.ResolvedCommit)
	workspaceGit(t, repo, "switch", "-c", "other", head)
	check("upstream_unverified")
	workspaceGit(t, repo, "switch", "--detach")
	check("upstream_unverified")
	workspaceGit(t, repo, "switch", "trunk")
	workspaceGit(t, repo, "merge", "--ff-only", r.TaskBranch)
	workspaceGit(t, repo, "commit", "--allow-empty", "-m", "Later change")
	workspaceGit(t, repo, "config", "core.excludesFile", filepath.Join(repo, "ignore"))
	if err := os.WriteFile(filepath.Join(repo, "ignore"), []byte("dist/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dist := mkdir(t, filepath.Join(r.Path, "dist"))
	if err := os.WriteFile(filepath.Join(dist, "app.js"), []byte("built"), 0600); err != nil {
		t.Fatal(err)
	}
	req.Reclaim.Attempt++
	for range 2 {
		got := reclaimCall(t, s, taskworkspace.ReclaimMethod, req)
		if got.Error != nil || got.State != "removed" || !StoragePathMissing(r.Path) {
			t.Fatalf("merged checkout was retained: %+v", got)
		}
	}
	if tip := strings.TrimSpace(workspaceGit(t, repo, "rev-parse", r.TaskBranch)); tip != head {
		t.Fatalf("task branch changed to %s", tip)
	}
}

func TestDeliveryProofBoundToRepositoryAndExactHead(t *testing.T) {
	id := testRepoIdentity(t, "web")
	head := strings.Repeat("1", 40)
	proof := taskworkspace.MergeProof{
		Repository: id, PRURL: id.CanonicalURL + "/pull/1", HeadOID: repository.CommitOID(head),
		ResultOID: repository.CommitOID(strings.Repeat("2", 40)), MergedAt: time.Now(),
	}
	var r taskworkspace.Instance
	r.Input.SourceSnapshot.Identity = id
	r.CurrentHead = head
	e := &Executor{}
	check := func(p taskworkspace.MergeProof, want string) {
		t.Helper()
		if code := e.proveReclaimHead(t.Context(), &r, []taskworkspace.MergeProof{p}, false); code != want {
			t.Fatalf("proof result %q, want %q", code, want)
		}
	}
	check(proof, "")
	bad := proof
	bad.MergedAt = time.Time{}
	check(bad, "upstream_unverified")
	bad = proof
	bad.ResultOID = "short"
	check(bad, "upstream_unverified")
	r.CurrentHead = strings.Repeat("3", 40)
	check(proof, "upstream_unverified")
	r.CurrentHead = head
	r.Input.SourceSnapshot.Identity = testRepoIdentity(t, "api")
	check(proof, "upstream_unverified")
}

type leaseHost struct {
	reclaimHost
	row           proto.Session
	stopped, busy bool
}

func (h *leaseHost) RuntimeSessions() []proto.Session { return []proto.Session{h.row} }

func (h *leaseHost) LaunchStopped(_ context.Context, root, id string, _ bool) bool {
	return h.stopped && root == h.row.Cwd && id == h.row.SessionID
}

func (h *leaseHost) ProcessBusy(context.Context, string) (bool, error) { return h.busy, nil }

func TestReclaimLaunchUnderReceiptLock(t *testing.T) {
	s, _, ready, req := reclaimLocalFixture(t)
	h := &leaseHost{row: proto.Session{SessionID: "session", Cwd: ready.Plan.RootPath, Status: proto.StatusDone}}
	s.host = h
	req.UseID = "launch_example"
	if got := reclaimCall(t, s, "acquire", req); got.Error != nil {
		t.Fatal(got.Error)
	}
	e, lock, err := s.LockBackendReceipt(req.WorkspaceID, "start", "")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := e.Launch(req.UseID, true, false).BeforeDispatch(h.row.SessionID); err != nil {
		t.Fatal(err)
	}
	if err := e.RecordLaunchSession(h.row.SessionID); err != nil {
		t.Fatal(err)
	}
	req.Reclaim = &taskworkspace.ReclaimRequest{Attempt: 1, ReconcileLaunches: true}
	if got := reclaimCall(t, s, taskworkspace.ReclaimMethod, req); got.Error == nil || got.Error.Code != "operation_busy" {
		t.Fatalf("concurrent start lost its lock: %+v", got)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	retain := func(code string) {
		t.Helper()
		req.Reclaim.Attempt++
		got := reclaimCall(t, s, taskworkspace.ReclaimMethod, req)
		if got.Error == nil || got.Error.Code != code || got.Launch == nil || len(got.Uses) != 1 || got.ReconciledAttempt != 0 {
			t.Fatalf("%s lost its lease: %+v", code, got)
		}
	}
	retain("worktree_in_use")
	h.stopped = true
	h.row.Starting = true
	retain("worktree_in_use")
	h.row.Starting, h.row.Status = false, proto.StatusWorking
	retain("worktree_in_use")
	h.row.Status = proto.StatusInterrupted
	h.busy = true
	retain("worktree_busy_process")
	h.busy = false
	req.Reclaim.ReconcileLaunches = false
	retain("worktree_in_use")
	req.Reclaim.ReconcileLaunches = true
	file := filepath.Join(ready.Plan.RootPath, "notes")
	if err := os.WriteFile(file, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	req.Reclaim.Attempt++
	got := reclaimCall(t, s, taskworkspace.ReclaimMethod, req)
	if got.Error == nil || got.Error.Code != "worktree_dirty" || got.Launch != nil || len(got.Uses) != 0 || got.ReconciledAttempt != req.Reclaim.Attempt {
		t.Fatalf("stopped lease and dirty checkout: %+v", got)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "keep" {
		t.Fatalf("lost work: %q %v", data, err)
	}
	if _, _, err := s.PinBackendSession(t.Context(), h.row.SessionID, h.row.Cwd, true); !errors.As(err, new(*taskworkspace.Problem)) {
		t.Fatalf("released session could resume: %v", err)
	}
}

func TestSelectedReclaimRechecksStoppedLeaseAndReplays(t *testing.T) {
	s, _, ready, req := reclaimLocalFixture(t)
	req.UseID = "launch_old"
	acquired := reclaimCall(t, s, "acquire", req)
	req.Reclaim = &taskworkspace.ReclaimRequest{ReconcileLaunches: true, Targets: []repository.StorageTarget{
		CheckoutStorageTarget(&ready, &ready.Repositories[0]),
	}}
	preview := reclaimCall(t, s, taskworkspace.ReclaimPreviewMethod, req)
	if acquired.Error != nil || len(preview.StoragePreview) != 1 || preview.StoragePreview[0].SkipReason != "" ||
		len(preview.Uses) != 1 || preview.Revision != acquired.Revision || preview.ReconciledAttempt != 0 {
		t.Fatalf("preview mutated the legacy lease or refused it: %+v", preview)
	}
	req.Reclaim.Targets[0] = preview.StoragePreview[0].StorageTarget
	req.Reclaim.Attempt = 11
	h := &leaseHost{row: proto.Session{SessionID: "active", Cwd: ready.Plan.RootPath, Status: proto.StatusWorking}}
	s.host = h
	refused := reclaimCall(t, s, taskworkspace.ReclaimSelectedMethod, req)
	if refused.Error == nil || refused.Error.Code != "worktree_in_use" || len(refused.Uses) != 1 {
		t.Fatalf("active session lost its lease: %+v", refused)
	}
	s.host = reclaimHost{}
	req.Reclaim.Attempt++
	changed := reclaimCall(t, s, taskworkspace.ReclaimSelectedMethod, req)
	if changed.Error == nil || changed.Error.Code != "resource_changed" || len(changed.Uses) != 1 {
		t.Fatalf("stale preview accepted: %+v", changed)
	}
	fresh := reclaimCall(t, s, taskworkspace.ReclaimPreviewMethod, req)
	req.Reclaim.Targets[0] = fresh.StoragePreview[0].StorageTarget
	req.Reclaim.Attempt++
	for range 2 {
		got := reclaimCall(t, s, taskworkspace.ReclaimSelectedMethod, req)
		if got.Error != nil || got.State != "removed" || len(got.Uses) != 0 || got.ReconciledAttempt != req.Reclaim.Attempt ||
			len(got.StorageRemovals) != 1 || !got.StorageRemovals[0].Removed {
			t.Fatalf("selection result: %+v", got)
		}
	}
}

func TestReclaimLocalSourceBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
	}{
		{"existing branch", "upstream_unverified"},
		{"detached source", "upstream_unverified"},
		{"reset primary", "worktree_unmerged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := workspaceTemp(t)
			s := testService(&Service{home: home, dir: filepath.Join(home, ".persona")})
			s.host = reclaimHost{}
			repo := initLocalTestRepo(t, "trunk")
			in := taskworkspace.LocalSourceRequest{Cwd: repo}
			switch tc.name {
			case "existing branch":
				in.TaskBranch = "topic/keep"
				workspaceGit(t, repo, "branch", in.TaskBranch)
			case "detached source":
				workspaceGit(t, repo, "switch", "--detach")
			}
			ready, req := executeLocalSourcePrepare(t, t.Context(), s, in)
			if ready.State != "ready" || ready.Error != nil {
				t.Fatalf("prepare: %+v", ready.Error)
			}
			r := ready.Repositories[0]
			switch tc.name {
			case "existing branch":
				if !r.Input.Local.ExistingBranch || r.TaskBranch != in.TaskBranch {
					t.Fatalf("expected existing branch: %+v", r)
				}
			case "detached source":
				if r.Input.RequestedRef.Kind != "commit" {
					t.Fatal(r.Input.RequestedRef)
				}
				workspaceGit(t, repo, "switch", "trunk")
			case "reset primary":
				workspaceGit(t, repo, "reset", "--hard", "HEAD~1")
			}
			req.UseID = "launch_old"
			if got := reclaimCall(t, s, "acquire", req); got.Error != nil {
				t.Fatal(got.Error)
			}
			e, lock, err := s.LockBackendReceipt(req.WorkspaceID, "start", "")
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			h := &leaseHost{row: proto.Session{SessionID: "stopped", Cwd: ready.Plan.RootPath, Status: proto.StatusInterrupted}, stopped: true}
			s.host = h
			if err := e.Launch(req.UseID, true, false).BeforeDispatch(h.row.SessionID); err != nil {
				t.Fatal(err)
			}
			if err := e.RecordLaunchSession(h.row.SessionID); err != nil {
				t.Fatal(err)
			}
			if err := lock.Close(); err != nil {
				t.Fatal(err)
			}
			req.Reclaim = &taskworkspace.ReclaimRequest{Attempt: 1, ReconcileLaunches: true}
			for range 2 {
				got := reclaimCall(t, s, taskworkspace.ReclaimMethod, req)
				if got.Error == nil || got.Error.Code != tc.reason || got.Cleanup != nil || got.Repositories[0].Removed ||
					got.Launch != nil || len(got.Uses) != 0 || got.ReconciledAttempt != req.Reclaim.Attempt {
					t.Fatalf("expected retained checkout and retired lease: %+v", got)
				}
				if head := strings.TrimSpace(workspaceGit(t, r.Path, "rev-parse", "HEAD")); head != r.ResolvedCommit {
					t.Fatalf("checkout head changed to %s", head)
				}
			}
		})
	}
}

func TestReclaimRetainsLocalBranchAfterSquash(t *testing.T) {
	for _, feature := range []bool{false, true} {
		s, repo, ready, req := reclaimLocalFixture(t)
		r := ready.Repositories[0]
		branch := r.TaskBranch
		if feature {
			branch = "fix/topic"
			workspaceGit(t, r.Path, "switch", "-c", branch)
		}
		if err := os.WriteFile(filepath.Join(r.Path, "file.txt"), []byte("feature"), 0600); err != nil {
			t.Fatal(err)
		}
		workspaceGit(t, r.Path, "commit", "-am", "Feature")
		head := strings.TrimSpace(workspaceGit(t, r.Path, "rev-parse", "HEAD"))
		workspaceGit(t, repo, "merge", "--squash", branch)
		workspaceGit(t, repo, "commit", "-m", "Squashed delivery")
		r.CurrentHead, r.CurrentBranch = head, "missing"
		if code := managedworkspace.VerifyLocalHead(t.Context(), &r); code != "upstream_unverified" {
			t.Fatalf("missing branch: %q", code)
		}
		r.CurrentBranch = "other"
		workspaceGit(t, repo, "branch", r.CurrentBranch, r.ResolvedCommit)
		if code := managedworkspace.VerifyLocalHead(t.Context(), &r); code != "upstream_unverified" {
			t.Fatalf("different branch tip: %q", code)
		}
		req.Reclaim = &taskworkspace.ReclaimRequest{Attempt: 1, ReconcileLaunches: true}
		got := reclaimCall(t, s, taskworkspace.ReclaimMethod, req)
		if got.Error != nil || got.State != "removed" || !StoragePathMissing(r.Path) {
			t.Fatalf("linked checkout retained: %+v", got)
		}
		if tip := strings.TrimSpace(workspaceGit(t, repo, "rev-parse", "refs/heads/"+branch+"^{commit}")); tip != head {
			t.Fatalf("branch lost its commit: %q", tip)
		}
	}
}

type refreshLeaseHost struct {
	reclaimHost
	cached, live, terminal bool
	scans                  int
}

func (h *refreshLeaseHost) AgentRunningIn(root string) (string, string, bool) {
	return "agent", root, h.cached || h.live
}

func (h *refreshLeaseHost) Refresh(context.Context) error {
	h.cached = false
	return nil
}

func (h *refreshLeaseHost) WorkspaceTerminalIn(string) bool { return h.terminal }

func (h *refreshLeaseHost) ProcessBusy(context.Context, string) (bool, error) {
	h.scans++
	return h.scans == 3, nil
}

func TestReclaimRefreshesCachedOwnerAndRechecksLateProcess(t *testing.T) {
	s, _, ready, req := reclaimLocalFixture(t)
	req.UseID = "launch_old"
	if got := reclaimCall(t, s, "acquire", req); got.Error != nil {
		t.Fatal(got.Error)
	}
	h := &refreshLeaseHost{live: true}
	s.host = h
	req.Reclaim = &taskworkspace.ReclaimRequest{ReconcileLaunches: true}
	retain := func(want string) {
		t.Helper()
		req.Reclaim.Attempt++
		got := reclaimCall(t, s, taskworkspace.ReclaimMethod, req)
		if got.Error == nil || got.Error.Code != want || len(got.Uses) != 1 || StoragePathMissing(ready.Plan.RootPath) {
			t.Fatalf("expected %s and retained lease: %+v", want, got)
		}
	}
	retain("worktree_in_use")
	h.live, h.terminal = false, true
	retain("worktree_terminal_open")
	h.terminal = false
	retain("worktree_busy_process")
	h.cached = true
	req.Reclaim.Attempt++
	got := reclaimCall(t, s, taskworkspace.ReclaimMethod, req)
	if got.Error != nil || got.State != "removed" || len(got.Uses) != 0 || got.ReconciledAttempt != req.Reclaim.Attempt {
		t.Fatalf("stale agent or lease pinned checkout: %+v", got)
	}
}
