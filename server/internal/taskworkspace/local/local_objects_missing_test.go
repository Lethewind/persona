package local

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/taskworkspace/local/managedworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

func initLocalTestRepo(t *testing.T, branch string) string {
	t.Helper()
	dir := workspaceTemp(t)
	workspaceGit(t, dir, "init")
	workspaceGit(t, dir, "symbolic-ref", "HEAD", "refs/heads/"+branch)
	workspaceGit(t, dir, "config", "user.name", "Example")
	workspaceGit(t, dir, "config", "user.email", "me@example.com")
	if err := os.WriteFile(filepath.Join(dir, "file.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	workspaceGit(t, dir, "add", ".")
	workspaceGit(t, dir, "commit", "-m", "Initial")
	if err := os.WriteFile(filepath.Join(dir, "file.txt"), []byte("updated\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "extra.txt"), []byte("extra\n"), 0600); err != nil {
		t.Fatal(err)
	}
	workspaceGit(t, dir, "add", ".")
	workspaceGit(t, dir, "commit", "-m", "Update files")
	return dir
}

func executeLocalPrepare(t *testing.T, ctx context.Context, s *Service, repo string) (taskworkspace.Record, taskworkspace.Request) {
	t.Helper()
	return executeLocalSourcePrepare(t, ctx, s, taskworkspace.LocalSourceRequest{Cwd: repo})
}

func executeLocalSourcePrepare(t *testing.T, ctx context.Context, s *Service, in taskworkspace.LocalSourceRequest) (taskworkspace.Record, taskworkspace.Request) {
	t.Helper()
	rawSrc, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.WorkspaceLocalSource(ctx, rawSrc)
	if err != nil {
		t.Fatal(err)
	}
	src := res.(taskworkspace.LocalSource)
	if src.Error != "" || src.Repository == nil {
		t.Fatalf("local source = %+v", src)
	}
	snap, err := repository.LocalSnapshot("example", "todo_example", *src.Repository)
	if err != nil {
		t.Fatal(err)
	}
	source := workspacenaming.Source{
		Manager: "example", TodoID: "todo_example", MachineID: "node_example", Title: "Example",
		PlannedAt: time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC), Timezone: "UTC",
		Rules: workspacenaming.Defaults(), Layout: repository.LayoutRoot, Repositories: snap,
		TaskBranch: in.TaskBranch,
	}
	preview := workspacenaming.Resolve(source, workspacenaming.NodeContext{Home: s.home, PersonaHome: s.dir})
	if preview.Plan == nil {
		t.Fatalf("resolve plan failed: %+v", preview)
	}
	req := taskworkspace.Request{WorkspaceID: "ws_missing_diag", OperationID: "op_missing_diag", Plan: *preview.Plan}
	rawReq, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.Execute(ctx, "prepare", rawReq, nil)
	if err != nil {
		t.Fatal(err)
	}
	return out.(taskworkspace.Record), req
}

func TestLocalTaskWorkspaceMissingObjectsDiagnostics(t *testing.T) {
	t.Run("partial clone reports repo path, promisor status, and working batch hydration hint", func(t *testing.T) {
		home := workspaceTemp(t)
		s := testService(&Service{home: home, dir: filepath.Join(home, ".persona")})
		upstream := initLocalTestRepo(t, "trunk")
		workspaceGit(t, upstream, "config", "uploadpack.allowFilter", "true")
		workspaceGit(t, upstream, "config", "uploadpack.allowAnySHA1InWant", "true")
		blobOID := strings.TrimSpace(workspaceGit(t, upstream, "rev-parse", "HEAD:file.txt"))
		commitOID := strings.TrimSpace(workspaceGit(t, upstream, "rev-parse", "HEAD"))

		repo := filepath.Join(workspaceTemp(t), "partial-repo")
		workspaceGit(t, home, "clone", "--no-local", "--no-checkout", "--filter=blob:none", upstream, repo)
		// Also configure modern Git promisor keys and a credential-bearing remote URL to verify no secret leaks.
		workspaceGit(t, repo, "config", "remote.origin.promisor", "true")
		workspaceGit(t, repo, "config", "remote.origin.partialclonefilter", "blob:none")
		workspaceGit(t, repo, "config", "remote.secret.url", "https://alice:top-secret-token@example.invalid/org/repo.git")

		missing := func() bool {
			return strings.Contains(workspaceGit(t, repo, "rev-list", "--objects", "--no-walk", "--missing=print", "HEAD"), "?"+blobOID)
		}
		if !missing() {
			t.Fatal("fixture must lack checkout blob")
		}

		ctx := i18n.With(t.Context(), i18n.En)
		got, req := executeLocalPrepare(t, ctx, s, repo)
		if got.Error == nil || got.Error.Code != "local_objects_missing" || got.Error.Stage != "worktree" ||
			got.Repositories[0].State != "source_ready" {
			t.Fatalf("unexpected prepare record: %+v", got)
		}
		if !missing() {
			t.Fatal("prepare fetched from remote despite offline isolation")
		}
		if tip, err := managedworkspace.RefTip(ctx, repo, "refs/heads/"+req.Plan.Repositories[0].TaskBranch); err != nil || tip != "" {
			t.Fatalf("preflight left task branch: %q, %v", tip, err)
		}

		reason := got.Error.Reason
		for _, want := range []string{
			repo,
			"trunk",
			"Partial clone",
			"promisor=true",
			"partialclonefilter=blob:none",
			"not corruption",
			"git rev-list --objects --no-walk --missing=print trunk --",
			"xargs git fetch --no-tags origin",
			"git config --unset remote.origin.partialclonefilter",
		} {
			if !strings.Contains(reason, want) {
				t.Errorf("reason missing %q:\n%s", want, reason)
			}
		}
		for _, forbidden := range []string{blobOID, commitOID, "top-secret-token", "example.invalid"} {
			if strings.Contains(reason, forbidden) {
				t.Errorf("reason leaked %q:\n%s", forbidden, reason)
			}
		}
		if n := utf8.RuneCountInString(got.Error.Error()); n > proto.CodedStartErrorMax {
			t.Errorf("full error exceeds CodedStartErrorMax (%d > %d): %s", n, proto.CodedStartErrorMax, got.Error.Error())
		}

		receiptPath := filepath.Join(s.dir, "task-workspaces", taskworkspace.Hash(req.WorkspaceID), "receipt.json")
		rawReceipt, err := os.ReadFile(receiptPath)
		if err != nil {
			t.Fatal(err)
		}
		var j journal
		if err := json.Unmarshal(rawReceipt, &j); err != nil {
			t.Fatal(err)
		}
		if summary := j.LastGitStderrSummary; summary == "" || summary == "unrecognized git diagnostic" ||
			strings.Contains(summary, blobOID) || strings.Contains(summary, commitOID) ||
			strings.Contains(summary, repo) || strings.Contains(summary, "top-secret-token") {
			t.Fatalf("unexpected receipt stderr summary: %q", summary)
		}

		// Execute the exact batch hydration command emitted in the diagnostic and confirm retry succeeds.
		start := strings.Index(reason, "cd ")
		end := strings.Index(reason[start:], ";")
		if start < 0 || end < 0 {
			t.Fatalf("could not extract hydration command from reason: %q", reason)
		}
		hydrateCmd := reason[start : start+end]
		cmd := exec.Command("sh", "-c", hydrateCmd)
		cmd.Env = taskworkspace.GitEnv(os.Environ())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("emitted hydration command failed: %v\ncmd: %s\nout: %s", err, hydrateCmd, out)
		}
		if missing() {
			t.Fatal("blob still missing after running emitted batch hydration command")
		}
		rawReq, _ := json.Marshal(req)
		retryOut, err := s.Execute(ctx, "prepare", rawReq, nil)
		if err != nil {
			t.Fatal(err)
		}
		retry := retryOut.(taskworkspace.Record)
		if retry.Error != nil || retry.State != "ready" {
			t.Fatalf("retry after batch hydration failed: %+v", retry)
		}
	})

	t.Run("non-partial-clone missing loose blob distinguishes corruption from partial clone", func(t *testing.T) {
		home := workspaceTemp(t)
		s := testService(&Service{home: home, dir: filepath.Join(home, ".persona")})
		repo := initLocalTestRepo(t, "trunk")
		blobOID := strings.TrimSpace(workspaceGit(t, repo, "rev-parse", "HEAD:file.txt"))
		commitOID := strings.TrimSpace(workspaceGit(t, repo, "rev-parse", "HEAD"))
		blobPath := filepath.Join(repo, ".git", "objects", blobOID[:2], blobOID[2:])
		if err := os.Rename(blobPath, blobPath+".saved"); err != nil {
			t.Fatal(err)
		}

		ctx := i18n.With(t.Context(), i18n.En)
		got, _ := executeLocalPrepare(t, ctx, s, repo)
		if got.Error == nil || got.Error.Code != "local_objects_missing" || got.Error.Stage != "worktree" {
			t.Fatalf("unexpected prepare record: %+v", got)
		}
		reason := got.Error.Reason
		for _, want := range []string{
			repo,
			"trunk",
			"partialclonefilter/promisor not configured",
			"corrupted or incomplete",
			"git -C " + repo + " fsck",
		} {
			if !strings.Contains(reason, want) {
				t.Errorf("non-partial reason missing %q:\n%s", want, reason)
			}
		}
		for _, forbidden := range []string{blobOID, commitOID, "Batch-hydrate", "git config --unset"} {
			if strings.Contains(reason, forbidden) {
				t.Errorf("non-partial reason must not contain %q:\n%s", forbidden, reason)
			}
		}
		if n := utf8.RuneCountInString(got.Error.Error()); n > proto.CodedStartErrorMax {
			t.Errorf("full error exceeds CodedStartErrorMax (%d > %d): %s", n, proto.CodedStartErrorMax, got.Error.Error())
		}
	})

	t.Run("detached HEAD never leaks raw commit OID", func(t *testing.T) {
		home := workspaceTemp(t)
		s := testService(&Service{home: home, dir: filepath.Join(home, ".persona")})
		upstream := initLocalTestRepo(t, "trunk")
		workspaceGit(t, upstream, "config", "uploadpack.allowFilter", "true")
		commitOID := strings.TrimSpace(workspaceGit(t, upstream, "rev-parse", "HEAD"))
		blobOID := strings.TrimSpace(workspaceGit(t, upstream, "rev-parse", "HEAD:file.txt"))

		repo := filepath.Join(workspaceTemp(t), "detached-partial")
		workspaceGit(t, home, "clone", "--no-local", "--no-checkout", "--filter=blob:none", upstream, repo)
		workspaceGit(t, repo, "update-ref", "--no-deref", "HEAD", commitOID)

		ctx := i18n.With(t.Context(), i18n.En)
		got, _ := executeLocalPrepare(t, ctx, s, repo)
		if got.Error == nil || got.Error.Code != "local_objects_missing" {
			t.Fatalf("unexpected prepare record: %+v", got)
		}
		if !strings.Contains(got.Error.Reason, "HEAD") {
			t.Errorf("detached HEAD reason should reference HEAD: %s", got.Error.Reason)
		}
		for _, forbidden := range []string{commitOID, blobOID} {
			if strings.Contains(got.Error.Reason, forbidden) {
				t.Errorf("detached HEAD reason leaked OID %q: %s", forbidden, got.Error.Reason)
			}
		}
	})

	t.Run("config parser sanitizes custom remotes, promisor-only, OID filters, and credentials", func(t *testing.T) {
		ctx := i18n.With(t.Context(), i18n.En)
		repo := "/srv/example/app"

		// Custom remote with both promisor and filter.
		custom := parseLocalPartialCloneConfig("remote.upstream.promisor true\nremote.upstream.partialclonefilter blob:none\n")
		if !custom.PartialClone || custom.Remote != "upstream" || !custom.Promisor || custom.Filter != "blob:none" || custom.FilterKey != "remote.upstream.partialclonefilter" {
			t.Fatalf("custom remote parse = %+v", custom)
		}
		msg := formatLocalObjectsMissingReason(i18n.From(ctx), repo, "main", custom)
		for _, want := range []string{"remote=upstream", "promisor=true", "partialclonefilter=blob:none", "xargs git fetch --no-tags upstream", "git config --unset remote.upstream.partialclonefilter"} {
			if !strings.Contains(msg, want) {
				t.Errorf("custom remote message missing %q: %s", want, msg)
			}
		}

		// Promisor-only without partialclonefilter omits unset hint.
		promisorOnly := parseLocalPartialCloneConfig("remote.origin.promisor true\n")
		if !promisorOnly.PartialClone || !promisorOnly.Promisor || promisorOnly.Filter != "" || promisorOnly.FilterKey != "" {
			t.Fatalf("promisor-only parse = %+v", promisorOnly)
		}
		msgOnly := formatLocalObjectsMissingReason(i18n.From(ctx), repo, "main", promisorOnly)
		if !strings.Contains(msgOnly, "promisor=true") || !strings.Contains(msgOnly, "xargs git fetch --no-tags origin") || strings.Contains(msgOnly, "--unset") {
			t.Errorf("unexpected promisor-only message: %s", msgOnly)
		}

		// Filter carrying a raw OID and remote carrying credentials must never leak either.
		rawOID := strings.Repeat("a1", 20)
		sanitized := parseLocalPartialCloneConfig(
			"remote.origin.promisor true\n" +
				"remote.origin.partialclonefilter sparse:oid=" + rawOID + "\n" +
				"remote.https://bob:secret-pass@evil.invalid.promisor true\n",
		)
		msgSanitized := formatLocalObjectsMissingReason(i18n.From(ctx), repo, "main", sanitized)
		if strings.Contains(msgSanitized, rawOID) || strings.Contains(msgSanitized, "secret-pass") || strings.Contains(msgSanitized, "evil.invalid") {
			t.Fatalf("sanitized message leaked OID or secret: %s", msgSanitized)
		}
		if !strings.Contains(msgSanitized, "partialclonefilter=configured") {
			t.Errorf("expected sanitized filter label, got: %s", msgSanitized)
		}

		// Unsafe-only promisor remote or extensions.partialClone must NOT substitute "origin"
		// and must suppress the copyable fetch command while keeping partial-clone diagnosis.
		unsafeOnly := parseLocalPartialCloneConfig("remote.mirror-" + rawOID + ".promisor true\nremote.mirror-" + rawOID + ".partialclonefilter blob:none\n")
		if !unsafeOnly.PartialClone || unsafeOnly.Remote != "" || !unsafeOnly.Promisor || unsafeOnly.Filter != "blob:none" || unsafeOnly.FilterKey != "" {
			t.Fatalf("unsafe-only remote parse = %+v", unsafeOnly)
		}
		unsafeExt := parseLocalPartialCloneConfig("extensions.partialclone mirror-" + rawOID + "\ncore.partialclonefilter blob:none\n")
		if !unsafeExt.PartialClone || unsafeExt.Remote != "" || !unsafeExt.Promisor || unsafeExt.Filter != "blob:none" || unsafeExt.FilterKey != "core.partialclonefilter" {
			t.Fatalf("unsafe extensions.partialclone parse = %+v", unsafeExt)
		}
		msgUnsafeOnly := formatLocalObjectsMissingReason(i18n.From(ctx), repo, "HEAD", unsafeOnly)
		for _, want := range []string{"Partial clone", "promisor=true", "partialclonefilter=blob:none", repo, "HEAD"} {
			if !strings.Contains(msgUnsafeOnly, want) {
				t.Errorf("unsafe-only remote message missing %q: %s", want, msgUnsafeOnly)
			}
		}
		for _, forbidden := range []string{rawOID, "mirror-", "origin", "git rev-list", "git fetch", "<commit>"} {
			if strings.Contains(msgUnsafeOnly, forbidden) {
				t.Errorf("unsafe-only remote message must not contain %q: %s", forbidden, msgUnsafeOnly)
			}
		}

		// Localized variants render without unreplaced placeholders.
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			for _, info := range []localPartialCloneInfo{custom, promisorOnly, unsafeOnly, unsafeExt, {}} {
				for _, ref := range []string{"main", ""} {
					rendered := formatLocalObjectsMissingReason(lang, repo, ref, info)
					if rendered == "" || strings.Contains(rendered, "{") || strings.Contains(rendered, "}") {
						t.Errorf("lang=%s ref=%q unreplaced placeholder or empty: %q", lang, ref, rendered)
					}
					if strings.Contains(rendered, "<commit>") {
						t.Errorf("lang=%s ref=%q must not emit shell redirection placeholder <commit>: %q", lang, ref, rendered)
					}
				}
			}
		}
	})

	t.Run("detached linked worktree hydrates frozen commit instead of main checkout", func(t *testing.T) {
		home := workspaceTemp(t)
		s := testService(&Service{home: home, dir: filepath.Join(home, ".persona")})
		upstream := initLocalTestRepo(t, "trunk")
		workspaceGit(t, upstream, "config", "uploadpack.allowFilter", "true")
		workspaceGit(t, upstream, "config", "uploadpack.allowAnySHA1InWant", "true")
		commit1 := strings.TrimSpace(workspaceGit(t, upstream, "rev-parse", "HEAD~1"))
		commit2 := strings.TrimSpace(workspaceGit(t, upstream, "rev-parse", "HEAD"))
		blob2 := strings.TrimSpace(workspaceGit(t, upstream, "rev-parse", commit2+":extra.txt"))

		repo := filepath.Join(workspaceTemp(t), "main-checkout")
		workspaceGit(t, home, "clone", "--no-local", "--no-checkout", "--filter=blob:none", upstream, repo)
		workspaceGit(t, repo, "config", "remote.origin.promisor", "true")
		workspaceGit(t, repo, "config", "remote.origin.partialclonefilter", "blob:none")
		// Put main checkout on commit1 and hydrate commit1 so main checkout has no missing objects.
		workspaceGit(t, repo, "update-ref", "refs/heads/trunk", commit1)
		workspaceGit(t, repo, "checkout", "trunk")

		// Create a detached linked worktree at commit2 without fetching commit2's blobs.
		wt := filepath.Join(workspaceTemp(t), "detached-linked-wt")
		workspaceGit(t, repo, "worktree", "add", "--no-checkout", "--detach", wt, commit2)

		missingCommit2 := func() bool {
			return strings.Contains(workspaceGit(t, repo, "rev-list", "--objects", "--no-walk", "--missing=print", commit2), "?"+blob2)
		}
		if !missingCommit2() {
			t.Fatal("fixture must lack commit2 blob while main checkout is at commit1")
		}

		ctx := i18n.With(t.Context(), i18n.En)
		got, req := executeLocalPrepare(t, ctx, s, wt)
		if got.Error == nil || got.Error.Code != "local_objects_missing" || got.Error.Stage != "worktree" {
			t.Fatalf("unexpected prepare record: %+v", got)
		}
		reason := got.Error.Reason
		if !strings.Contains(reason, "cd "+wt+" && git rev-list --objects --no-walk --missing=print HEAD --") {
			t.Fatalf("detached linked worktree should target linked worktree HEAD, not main checkout:\nwt=%s\nmain=%s\nreason=%s", wt, repo, reason)
		}
		if strings.Contains(reason, repo) {
			t.Errorf("detached linked worktree reason should not point at main checkout %q:\n%s", repo, reason)
		}
		for _, forbidden := range []string{commit1, commit2, blob2} {
			if strings.Contains(reason, forbidden) {
				t.Errorf("detached linked worktree reason leaked OID %q:\n%s", forbidden, reason)
			}
		}

		// Execute the exact emitted hydration command and confirm it hydrates commit2 so retry succeeds.
		start := strings.Index(reason, "cd ")
		end := strings.Index(reason[start:], ";")
		if start < 0 || end < 0 {
			t.Fatalf("could not extract hydration command from reason: %q", reason)
		}
		hydrateCmd := reason[start : start+end]
		cmd := exec.Command("sh", "-c", hydrateCmd)
		cmd.Env = taskworkspace.GitEnv(os.Environ())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("emitted hydration command failed: %v\ncmd: %s\nout: %s", err, hydrateCmd, out)
		}
		if missingCommit2() {
			t.Fatal("commit2 blob still missing after running emitted hydration command")
		}
		rawReq, _ := json.Marshal(req)
		retryOut, err := s.Execute(ctx, "prepare", rawReq, nil)
		if err != nil {
			t.Fatal(err)
		}
		retry := retryOut.(taskworkspace.Record)
		if retry.Error != nil || retry.State != "ready" {
			t.Fatalf("retry after detached linked worktree hydration failed: %+v", retry)
		}
	})

	t.Run("moved branch ref omits mismatched branch and avoids hydrating wrong HEAD", func(t *testing.T) {
		home := workspaceTemp(t)
		s := testService(&Service{home: home, dir: filepath.Join(home, ".persona")})
		upstream := initLocalTestRepo(t, "trunk")
		workspaceGit(t, upstream, "config", "uploadpack.allowFilter", "true")
		commit1 := strings.TrimSpace(workspaceGit(t, upstream, "rev-parse", "HEAD~1"))
		commit2 := strings.TrimSpace(workspaceGit(t, upstream, "rev-parse", "HEAD"))
		blob2 := strings.TrimSpace(workspaceGit(t, upstream, "rev-parse", commit2+":extra.txt"))

		repo := filepath.Join(workspaceTemp(t), "moved-branch-repo")
		workspaceGit(t, home, "clone", "--no-local", "--no-checkout", "--filter=blob:none", upstream, repo)
		workspaceGit(t, repo, "config", "remote.origin.promisor", "true")
		workspaceGit(t, repo, "config", "remote.origin.partialclonefilter", "blob:none")

		// Freeze snapshot while trunk points to commit2.
		ctx := i18n.With(t.Context(), i18n.En)
		rawSrc, err := json.Marshal(taskworkspace.LocalSourceRequest{Cwd: repo})
		if err != nil {
			t.Fatal(err)
		}
		res, err := s.WorkspaceLocalSource(ctx, rawSrc)
		if err != nil {
			t.Fatal(err)
		}
		src := res.(taskworkspace.LocalSource)
		if src.Error != "" || src.Repository == nil {
			t.Fatalf("local source = %+v", src)
		}
		snap, err := repository.LocalSnapshot("example", "todo_moved", *src.Repository)
		if err != nil {
			t.Fatal(err)
		}
		source := workspacenaming.Source{
			Manager: "example", TodoID: "todo_moved", MachineID: "node_example", Title: "Moved",
			PlannedAt: time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC), Timezone: "UTC",
			Rules: workspacenaming.Defaults(), Layout: repository.LayoutRoot, Repositories: snap,
		}
		preview := workspacenaming.Resolve(source, workspacenaming.NodeContext{Home: s.home, PersonaHome: s.dir})
		if preview.Plan == nil {
			t.Fatalf("resolve plan failed: %+v", preview)
		}

		// Move trunk (and HEAD) away from commit2 to commit1 before prepare runs.
		workspaceGit(t, repo, "update-ref", "refs/heads/trunk", commit1)

		req := taskworkspace.Request{WorkspaceID: "ws_moved_branch", OperationID: "op_moved_branch", Plan: *preview.Plan}
		rawReq, _ := json.Marshal(req)
		out, err := s.Execute(ctx, "prepare", rawReq, nil)
		if err != nil {
			t.Fatal(err)
		}
		got := out.(taskworkspace.Record)
		if got.Error == nil || got.Error.Code != "local_objects_missing" {
			t.Fatalf("unexpected prepare record: %+v", got)
		}
		reason := got.Error.Reason
		for _, want := range []string{
			repo,
			"Partial clone",
			"promisor=true",
			"partialclonefilter=blob:none",
			"the target commit",
			"not corruption",
			"git -C " + repo + " config --unset remote.origin.partialclonefilter",
		} {
			if !strings.Contains(reason, want) {
				t.Errorf("moved branch reason missing %q:\n%s", want, reason)
			}
		}
		for _, forbidden := range []string{"trunk", "<commit>", "git rev-list", "git fetch", "--missing=print", commit1, commit2, blob2} {
			if strings.Contains(reason, forbidden) {
				t.Errorf("moved branch reason must not contain %q:\n%s", forbidden, reason)
			}
		}
	})

	t.Run("ambiguous short branch name uses fully qualified ref matching frozen commit", func(t *testing.T) {
		home := workspaceTemp(t)
		s := testService(&Service{home: home, dir: filepath.Join(home, ".persona")})
		upstream := initLocalTestRepo(t, "release")
		workspaceGit(t, upstream, "config", "uploadpack.allowFilter", "true")
		workspaceGit(t, upstream, "config", "uploadpack.allowAnySHA1InWant", "true")
		commit1 := strings.TrimSpace(workspaceGit(t, upstream, "rev-parse", "HEAD~1"))
		commit2 := strings.TrimSpace(workspaceGit(t, upstream, "rev-parse", "HEAD"))
		blob2 := strings.TrimSpace(workspaceGit(t, upstream, "rev-parse", commit2+":extra.txt"))

		repo := filepath.Join(workspaceTemp(t), "ambiguous-ref-repo")
		workspaceGit(t, home, "clone", "--no-local", "--no-checkout", "--filter=blob:none", upstream, repo)
		workspaceGit(t, repo, "config", "remote.origin.promisor", "true")
		// Tag named "release" points to commit1, shadowing branch "refs/heads/release" (commit2).
		workspaceGit(t, repo, "tag", "release", commit1)

		ctx := i18n.With(t.Context(), i18n.En)
		got, req := executeLocalPrepare(t, ctx, s, repo)
		if got.Error == nil || got.Error.Code != "local_objects_missing" {
			t.Fatalf("unexpected prepare record: %+v", got)
		}
		reason := got.Error.Reason
		if !strings.Contains(reason, "--missing=print refs/heads/release --") {
			t.Fatalf("ambiguous branch should use fully qualified refs/heads/release:\n%s", reason)
		}
		start := strings.Index(reason, "cd ")
		end := strings.Index(reason[start:], ";")
		if start < 0 || end < 0 {
			t.Fatalf("could not extract hydration command from reason: %q", reason)
		}
		hydrateCmd := reason[start : start+end]
		cmd := exec.Command("sh", "-c", hydrateCmd)
		cmd.Env = taskworkspace.GitEnv(os.Environ())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("emitted hydration command failed: %v\ncmd: %s\nout: %s", err, hydrateCmd, out)
		}
		if strings.Contains(workspaceGit(t, repo, "rev-list", "--objects", "--no-walk", "--missing=print", commit2), "?"+blob2) {
			t.Fatal("commit2 blob still missing after running emitted fully-qualified hydration command")
		}
		rawReq, _ := json.Marshal(req)
		retryOut, err := s.Execute(ctx, "prepare", rawReq, nil)
		if err != nil {
			t.Fatal(err)
		}
		if retry := retryOut.(taskworkspace.Record); retry.Error != nil || retry.State != "ready" {
			t.Fatalf("retry failed: %+v", retry)
		}
	})

	t.Run("Git truthy and falsy boolean promisor config parsing", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			raw      string
			wantPC   bool
			wantProm bool
		}{
			{name: "yes", raw: "remote.origin.promisor yes\n", wantPC: true, wantProm: true},
			{name: "YES", raw: "remote.origin.promisor YES\n", wantPC: true, wantProm: true},
			{name: "on", raw: "remote.origin.promisor on\n", wantPC: true, wantProm: true},
			{name: "ON", raw: "remote.origin.promisor ON\n", wantPC: true, wantProm: true},
			{name: "1", raw: "remote.origin.promisor 1\n", wantPC: true, wantProm: true},
			{name: "valueless plain", raw: "remote.origin.promisor\n", wantPC: true, wantProm: true},
			{name: "valueless null", raw: "remote.origin.promisor\x00", wantPC: true, wantProm: true},
			{name: "null yes", raw: "remote.origin.promisor\nyes\x00", wantPC: true, wantProm: true},
			{name: "false", raw: "remote.origin.promisor false\n", wantPC: false, wantProm: false},
			{name: "no", raw: "remote.origin.promisor no\n", wantPC: false, wantProm: false},
			{name: "off", raw: "remote.origin.promisor off\n", wantPC: false, wantProm: false},
			{name: "0", raw: "remote.origin.promisor 0\n", wantPC: false, wantProm: false},
			{name: "empty null", raw: "remote.origin.promisor\n\x00", wantPC: false, wantProm: false},
			{name: "last value wins off", raw: "remote.origin.promisor yes\nremote.origin.promisor off\n", wantPC: false, wantProm: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got := parseLocalPartialCloneConfig(tc.raw)
				if got.PartialClone != tc.wantPC || got.Promisor != tc.wantProm {
					t.Fatalf("parseLocalPartialCloneConfig(%q) = %+v, want PartialClone=%v Promisor=%v", tc.raw, got, tc.wantPC, tc.wantProm)
				}
			})
		}

		// End-to-end repo check: promisor-only configured with "yes" (no partialclonefilter)
		// must be classified as partial clone, not corruption.
		home := workspaceTemp(t)
		s := testService(&Service{home: home, dir: filepath.Join(home, ".persona")})
		repo := initLocalTestRepo(t, "trunk")
		workspaceGit(t, repo, "config", "remote.origin.promisor", "yes")
		blobOID := strings.TrimSpace(workspaceGit(t, repo, "rev-parse", "HEAD:file.txt"))
		blobPath := filepath.Join(repo, ".git", "objects", blobOID[:2], blobOID[2:])
		if err := os.Rename(blobPath, blobPath+".saved"); err != nil {
			t.Fatal(err)
		}
		ctx := i18n.With(t.Context(), i18n.En)
		got, _ := executeLocalPrepare(t, ctx, s, repo)
		if got.Error == nil || got.Error.Code != "local_objects_missing" {
			t.Fatalf("unexpected prepare record: %+v", got)
		}
		if !strings.Contains(got.Error.Reason, "Partial clone (promisor=true)") || !strings.Contains(got.Error.Reason, "xargs git fetch --no-tags origin") {
			t.Errorf("promisor=yes repo misclassified:\n%s", got.Error.Reason)
		}
		if strings.Contains(got.Error.Reason, "corrupted") || strings.Contains(got.Error.Reason, "fsck") {
			t.Errorf("promisor=yes repo must not report corruption:\n%s", got.Error.Reason)
		}
	})

	t.Run("rejects embedded 40-hex and 64-hex object IDs in branch and remote names", func(t *testing.T) {
		sha1 := strings.Repeat("a1", 20)
		sha256 := strings.Repeat("b2", 32)
		for _, badRef := range []string{
			sha1,
			sha256,
			"review/" + sha1,
			"release-" + sha1 + "-rc1",
			"ci/" + sha256 + "/build",
			"ref" + sha1,
		} {
			if isSafeGitRefLabel(badRef) {
				t.Errorf("isSafeGitRefLabel(%q) = true, want false", badRef)
			}
		}
		for _, badRemote := range []string{
			sha1,
			sha256,
			"mirror-" + sha1,
			"upstream_" + sha256,
		} {
			if isSafeGitRemoteName(badRemote) {
				t.Errorf("isSafeGitRemoteName(%q) = true, want false", badRemote)
			}
		}

		// End-to-end check: branch with embedded SHA-1 and unsafe-only promisor remote
		// with embedded SHA-256 must never leak either OID, must keep partial-clone diagnosis
		// with repo path and HEAD, and must suppress the fetch command rather than fabricating "origin".
		home := workspaceTemp(t)
		s := testService(&Service{home: home, dir: filepath.Join(home, ".persona")})
		repo := initLocalTestRepo(t, "review/"+sha1)
		workspaceGit(t, repo, "config", "remote.mirror-"+sha256+".promisor", "on")
		workspaceGit(t, repo, "config", "remote.mirror-"+sha256+".partialclonefilter", "blob:none")
		blobOID := strings.TrimSpace(workspaceGit(t, repo, "rev-parse", "HEAD:file.txt"))
		commitOID := strings.TrimSpace(workspaceGit(t, repo, "rev-parse", "HEAD"))
		blobPath := filepath.Join(repo, ".git", "objects", blobOID[:2], blobOID[2:])
		if err := os.Rename(blobPath, blobPath+".saved"); err != nil {
			t.Fatal(err)
		}
		ctx := i18n.With(t.Context(), i18n.En)
		got, _ := executeLocalPrepare(t, ctx, s, repo)
		if got.Error == nil || got.Error.Code != "local_objects_missing" {
			t.Fatalf("unexpected prepare record: %+v", got)
		}
		reason := got.Error.Reason
		for _, want := range []string{repo, "Partial clone", "promisor=true", "partialclonefilter=blob:none", "HEAD", "not corruption"} {
			if !strings.Contains(reason, want) {
				t.Errorf("expected partial-clone diagnostic containing %q:\n%s", want, reason)
			}
		}
		for _, forbidden := range []string{sha1, sha256, blobOID, commitOID, "mirror-", "origin", "git rev-list", "git fetch", "<commit>"} {
			if strings.Contains(reason, forbidden) {
				t.Errorf("reason leaked or emitted unsafe command token %q:\n%s", forbidden, reason)
			}
		}
	})
}
