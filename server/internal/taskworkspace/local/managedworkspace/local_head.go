package managedworkspace

import (
	"context"
	"errors"
	"os/exec"
	"strings"

	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// VerifyLocalHead runs offline against the attested common directory. Only
// the original source branch, still checked out in the primary repository,
// can prove integration. An existing task branch cannot witness itself.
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
	if _, err := ReadGit(ctx, r.CommonDir, "merge-base", "--is-ancestor", r.CurrentHead, tip); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return "worktree_unmerged"
		}
		return "inspection_failed"
	}
	return ""
}
