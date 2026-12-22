package managedworkspace

import (
	"context"
	"errors"
	"os/exec"
	"strings"

	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// VerifyLocalHead runs offline against the attested common directory. The
// original source branch must still be checked out in the primary repository.
func VerifyLocalHead(ctx context.Context, r *taskworkspace.Instance) string {
	local := r.Input.Local
	ref := r.Input.RequestedRef
	if local == nil || local.ExistingBranch || local.CommonDir != r.CommonDir ||
		r.Input.SourceSnapshot != (repositorywire.SourceSnapshot{}) || ref.Kind != "branch" ||
		!repositorywire.FullOID(r.CurrentHead) || r.CurrentBranch == "" {
		return "upstream_unverified"
	}
	source := "refs/heads/" + strings.TrimPrefix(ref.Value, "refs/heads/")
	if source != r.ResolvedRef || source == "refs/heads/"+r.CurrentBranch || source == "refs/heads/"+r.TaskBranch {
		return "upstream_unverified"
	}
	branch, err := ReadGit(ctx, r.CommonDir, "symbolic-ref", "--quiet", "HEAD")
	if err != nil || branch != source {
		return "upstream_unverified"
	}
	tip, err := RefTip(ctx, r.CommonDir, source+"^{commit}")
	if err != nil || !repositorywire.FullOID(tip) {
		return "upstream_unverified"
	}
	if _, err := ReadGit(ctx, r.CommonDir, "merge-base", "--is-ancestor", r.CurrentHead, tip); err == nil {
		return ""
	} else if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 1 {
		return "inspection_failed"
	}

	// A squash merge need not contain the original commits. Removing this
	// linked checkout keeps its direct branch in the common repository.
	// Refuse a reset source or a checkout unrelated to the prepared base.
	if !repositorywire.FullOID(local.Commit) || local.Commit != r.ResolvedCommit {
		return "upstream_unverified"
	}
	for _, end := range []string{tip, r.CurrentHead} {
		if _, err := ReadGit(ctx, r.CommonDir, "merge-base", "--is-ancestor", local.Commit, end); err != nil {
			return "worktree_unmerged"
		}
	}
	retained := "refs/heads/" + r.CurrentBranch
	got, err := ReadGit(ctx, r.CommonDir, "for-each-ref", "--format=%(refname) %(objectname)%(symref)", retained)
	if err != nil || got != retained+" "+r.CurrentHead {
		return "upstream_unverified"
	}
	return ""
}
